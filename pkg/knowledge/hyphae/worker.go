package hyphae

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"m31labs.dev/buckley/pkg/secretsafety"
)

const (
	workerTimeout        = 15 * time.Second
	workerMaxBytes       = 6000
	workerMaxReportBytes = 4000
)

var (
	workerSpaceURI = regexp.MustCompile(`^hypha://[A-Za-z0-9_-][A-Za-z0-9_.-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
	workerObjectID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,159}$`)
)

// WorkerAction runs a bounded Hyphae pulse, show, or report action for the project space discovered from dir.
func WorkerAction(ctx context.Context, dir, pin, identity, action, value string) (string, error) {
	return workerAction(ctx, dir, pin, identity, action, value, defaultBinary, runCommand)
}

func workerAction(ctx context.Context, dir, pin, identity, action, value, binary string, run commandRunner) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if run == nil {
		run = runCommand
	}
	ctx, cancel := context.WithTimeout(ctx, workerTimeout)
	defer cancel()
	space, found, err := DiscoverProjectSpace(ctx, binary, dir, pin, run)
	if err != nil {
		return "", fmt.Errorf("discover Hyphae space: %w", err)
	}
	if !found || space.URI == "" {
		return "", fmt.Errorf("discover Hyphae space: no matching project space")
	}
	uri := strings.TrimSpace(space.URI)
	if !workerSpaceURI.MatchString(uri) {
		return "", fmt.Errorf("discover Hyphae space: invalid URI %q", uri)
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "pulse":
		out, err := run(ctx, binary, "pulse", "--space", uri, "--window", "30d", "--format", "text")
		if err != nil {
			return "", fmt.Errorf("hypha pulse: %w", err)
		}
		if err := checkNoSecret(out); err != nil {
			return "", err
		}
		return workerResult(uri, out), nil
	case "show":
		id := strings.TrimSpace(value)
		if !workerObjectID.MatchString(id) {
			return "", fmt.Errorf("hypha show: invalid object id")
		}
		out, err := run(ctx, binary, "show", uri+"/object/"+id, "--format", "json")
		if err != nil {
			return "", fmt.Errorf("hypha show: %w", err)
		}
		var env struct {
			Data struct {
				ID      string `json:"id"`
				SpaceID string `json:"space_id"`
				Title   string `json:"title"`
				Status  string `json:"status"`
				Summary string `json:"summary"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			return "", fmt.Errorf("hypha show: decode: %w", err)
		}
		if env.Data.ID != id || env.Data.SpaceID != strings.TrimPrefix(uri, "hypha://") {
			return "", fmt.Errorf("hypha show: returned object does not match request")
		}
		result := []byte(env.Data.ID + "\n" + env.Data.Title + "\n" + env.Data.Status + "\n" + env.Data.Summary)
		if err := checkNoSecret(result); err != nil {
			return "", err
		}
		return workerResult(uri, result), nil
	case "report":
		return workerReport(ctx, binary, run, uri, identity, value)
	default:
		return "", fmt.Errorf("hypha worker: unsupported action %q", action)
	}
}

func workerReport(ctx context.Context, binary string, run commandRunner, uri, identity, value string) (string, error) {
	identity = strings.TrimSpace(identity)
	if identity == "" || !strings.HasPrefix(identity, "identity://") || len(identity) == len("identity://") || strings.IndexFunc(identity, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", fmt.Errorf("hypha report: explicit identity:// identity required")
	}
	body := strings.TrimSpace(value)
	if len(body) == 0 || len(body) > workerMaxReportBytes {
		return "", fmt.Errorf("hypha report: value must be 1..4000 bytes")
	}
	if err := validateReportValue(body); err != nil {
		return "", err
	}
	if err := checkNoSecret([]byte(body)); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "buckley-hyphae-report-*")
	if err != nil {
		return "", fmt.Errorf("hypha report: create temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "report.md")
	if _, err := run(ctx, binary, "spore", "new", "--space", uri, "--kind", "report", "--title", "Buckley subagent report", "--out", path); err != nil {
		return "", fmt.Errorf("hypha spore new: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("hypha report: read generated template: %w", err)
	}
	content := string(data)
	if !validTemplateSpace(content, uri) {
		return "", fmt.Errorf("hypha report: generated template space does not match target space")
	}
	trailing := "\nExplain what should change and why.\n"
	if strings.Count(content, trailing) != 1 {
		return "", fmt.Errorf("hypha report: trailing placeholder not found exactly once")
	}
	content = strings.Replace(content, trailing, "\nA concise proposal is described above.\n", 1)
	placeholder := "\n        Describe the proposal and cite its sources.\n"
	if strings.Count(content, placeholder) != 1 {
		return "", fmt.Errorf("hypha report: proposal placeholder not found exactly once")
	}
	indented := "\n        " + strings.ReplaceAll(body, "\n", "\n        ") + "\n"
	content = strings.Replace(content, placeholder, indented, 1)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		return "", fmt.Errorf("hypha report: write report: %w", err)
	}
	out, err := run(ctx, binary, "spore", "submit", path, "--sign", "--as", identity, "--format", "text")
	if err != nil {
		return "", fmt.Errorf("hypha spore submit: %w", err)
	}
	return workerResult(uri, out), nil
}

func checkNoSecret(b []byte) error {
	if secretsafety.AutomaticDisclosureSecretContent(b) {
		return fmt.Errorf("hypha worker: secret-like content detected")
	}
	return nil
}

func validTemplateSpace(content, uri string) bool {
	top, indented, other := 0, 0, 0
	for _, line := range strings.Split(content, "\n") {
		switch {
		case line == "space: "+uri:
			top++
		case line == "        space: "+uri:
			indented++
		case strings.HasPrefix(strings.TrimSpace(line), "space:"):
			other++
		}
	}
	return top == 1 && indented == 1 && other == 0
}

func validateReportValue(v string) error {
	for _, r := range v {
		if r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029' || r == '\ufeff' {
			return fmt.Errorf("hypha report: value contains a YAML line break")
		}
		if r != '\n' && unicode.IsControl(r) {
			return fmt.Errorf("hypha report: value contains control characters")
		}
	}
	return nil
}

func workerResult(uri string, out []byte) string {
	s := uri + "\n" + string(out)
	return utf8Prefix(s, workerMaxBytes)
}
