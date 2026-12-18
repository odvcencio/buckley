package builtin

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/overlay"
)

const (
	// Set to "off" to skip probes, "syntax" for syntax checks only,
	// or "gopls" for Go language server diagnostics before build fallback.
	postEditDiagnosticsEnv = "BUCKLEY_EDIT_DIAGNOSTICS"

	postEditDiagnosticsTimeout  = 10 * time.Second
	postEditDiagnosticsMaxBytes = 2 * 1024
)

// attachPostEditDiagnostics runs a fast probe after a successful
// edit_file/write_file write — `go build` (or `go test -c` for test
// files) against the package containing a Go absPath, or tree-sitter
// syntax diagnostics for other files — and appends any errors to the
// Result as a bounded "diagnostics" field. For Go files it is a no-op
// when no go.mod covers the file or the go toolchain is unavailable.
// It is a no-op for all files when BUCKLEY_EDIT_DIAGNOSTICS=off.
func attachPostEditDiagnostics(result *Result, absPath string) {
	if result == nil || !result.Success {
		return
	}
	diagnostics := postEditDiagnostics(context.Background(), absPath)
	if diagnostics == "" {
		return
	}
	if result.Data == nil {
		result.Data = make(map[string]any)
	}
	result.Data["diagnostics"] = diagnostics
	if result.DisplayData == nil {
		result.DisplayData = make(map[string]any)
	}
	result.DisplayData["diagnostics"] = diagnostics
	result.ShouldAbridge = true
}

// postEditDiagnostics returns bounded failure output for absPath —
// `go build`/`go test -c` for Go files, tree-sitter syntax diagnostics
// for other files — or "" when clean or the probe does not apply.
func postEditDiagnostics(parent context.Context, absPath string) string {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv(postEditDiagnosticsEnv)))
	if mode == "off" {
		return ""
	}
	if filepath.Ext(absPath) != ".go" {
		if diag := syntaxDiagnosticsForFile(absPath); diag != "" {
			return diag
		}
		if mode == "syntax" {
			return ""
		}
		return nonGoTypecheckDiagnostics(parent, absPath)
	}
	if mode == "syntax" {
		return syntaxDiagnosticsForGoFile(absPath)
	}
	packageDir := filepath.Dir(absPath)
	root := findGoModDir(packageDir)
	if root == "" {
		return syntaxDiagnosticsForGoFile(absPath)
	}
	if mode == "gopls" {
		if text, ok := goDocumentDiagnostics(parent, root, absPath); ok {
			return text
		}
	}
	if _, err := exec.LookPath("go"); err != nil {
		return ""
	}

	isTest := strings.HasSuffix(absPath, "_test.go")
	key := packageDir + "|" + strconv.FormatBool(isTest)
	return postEditDiagFlight.do(key, func() string {
		ctx, cancel := context.WithTimeout(parent, postEditDiagnosticsTimeout)
		defer cancel()
		var scratch string
		var err error
		if envTmp := strings.TrimSpace(os.Getenv("GOTMPDIR")); envTmp != "" {
			scratch, err = os.MkdirTemp(envTmp, "buckley-diagnostics-")
			if err == nil {
				defer os.RemoveAll(scratch)
				scratch, err = filepath.Abs(scratch)
			}
		} else {
			scratch, err = sharedDiagnosticsTmpDir()
		}
		if err != nil {
			text := fmt.Sprintf("diagnostics probe unavailable: %v", err)
			return boundDiagnostics(text, int64(len(text)))
		}

		var cmd *exec.Cmd
		if isTest {
			cmd = exec.CommandContext(ctx, "go", "test", "-c", "-o", os.DevNull, ".")
		} else {
			cmd = exec.CommandContext(ctx, "go", "build", "-o", os.DevNull, ".")
		}
		cmd.Dir = packageDir
		cmd.Env = mergeEnv(nil, map[string]string{"GOTMPDIR": scratch, "TMPDIR": scratch, "TMP": scratch, "TEMP": scratch})
		configureCommandCancellation(cmd)
		defer func() {
			if cmd.Process != nil {
				_ = cmd.Cancel()
			}
		}()
		output := newLimitedBuffer(postEditDiagnosticsMaxBytes)
		cmd.Stdout, cmd.Stderr = output, output
		err = cmd.Run()
		if err == nil {
			return ""
		}
		if ctx.Err() != nil {
			return "diagnostics probe canceled: " + ctx.Err().Error()
		}

		text := strings.TrimSpace(output.String())
		total := output.TotalBytes()
		if text == "" {
			text = err.Error()
			total = max(total, int64(len(text)))
		} else {
			enriched := appendDiagnosticSourceContext(text, absPath)
			if enriched != text {
				text = enriched
				total = max(total, int64(len(text)))
			}
		}
		return boundDiagnostics(text, total)
	})
}

func nonGoTypecheckDiagnostics(parent context.Context, absPath string) string {
	ext := strings.ToLower(filepath.Ext(absPath))
	switch ext {
	case ".py":
		bin := findLocalBinaryUpward(filepath.Dir(absPath), filepath.Join(".venv", "bin", "ruff"))
		if bin == "" {
			var err error
			bin, err = exec.LookPath("ruff")
			if err != nil {
				return ""
			}
		}
		return postEditDiagFlight.do("py|"+absPath, func() string {
			return runNonGoDiagnosticsProbe(parent, bin, []string{"check", "--output-format=concise", absPath}, filepath.Dir(absPath), absPath, nil)
		})
	case ".ts", ".tsx", ".mts", ".cts":
		tsconfigDir := findNearestFileDir(filepath.Dir(absPath), "tsconfig.json")
		if tsconfigDir == "" {
			return ""
		}
		bin := findLocalBinaryUpward(filepath.Dir(absPath), filepath.Join("node_modules", ".bin", "tsc"))
		if bin == "" {
			var err error
			bin, err = exec.LookPath("tsc")
			if err != nil {
				return ""
			}
		}
		return postEditDiagFlight.do("ts|"+tsconfigDir, func() string {
			tsconfigPath := filepath.Join(tsconfigDir, "tsconfig.json")
			return runNonGoDiagnosticsProbe(parent, bin, []string{"--noEmit", "--pretty", "false", "-p", tsconfigPath}, tsconfigDir, absPath, nil)
		})
	case ".rs":
		crateDir := findNearestFileDir(filepath.Dir(absPath), "Cargo.toml")
		if crateDir == "" {
			return ""
		}
		bin, err := exec.LookPath("cargo")
		if err != nil {
			return ""
		}
		args := []string{"check", "--message-format=short"}
		if strings.Contains(filepath.ToSlash(absPath), "/tests/") {
			args = append(args, "--tests")
		}
		return postEditDiagFlight.do("rs|"+crateDir, func() string {
			var extraEnv map[string]string
			if strings.TrimSpace(os.Getenv("CARGO_TARGET_DIR")) == "" {
				if base, berr := sharedDiagnosticsTmpDir(); berr == nil && base != "" {
					extraEnv = map[string]string{"CARGO_TARGET_DIR": filepath.Join(base, "cargo-target")}
				}
			}
			return runNonGoDiagnosticsProbe(parent, bin, args, crateDir, absPath, extraEnv)
		})
	default:
		return ""
	}
}

func runNonGoDiagnosticsProbe(parent context.Context, bin string, args []string, dir, absPath string, extraEnv map[string]string) string {
	ctx, cancel := context.WithTimeout(parent, postEditDiagnosticsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = mergeEnv(nil, extraEnv)
	}
	configureCommandCancellation(cmd)
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Cancel()
		}
	}()
	output := newLimitedBuffer(postEditDiagnosticsMaxBytes)
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Run()
	if err == nil {
		return ""
	}
	if ctx.Err() != nil {
		return ""
	}
	text := strings.TrimSpace(output.String())
	total := output.TotalBytes()
	if text == "" {
		return ""
	}
	if enriched := appendDiagnosticSourceContext(text, absPath); enriched != text {
		text = enriched
		total = max(total, int64(len(text)))
	}
	return boundDiagnostics(text, total)
}

func findNearestFileDir(dir, filename string) string {
	dir = filepath.Clean(dir)
	for {
		if info, err := os.Stat(filepath.Join(dir, filename)); err == nil && !info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func findLocalBinaryUpward(startDir, relBinary string) string {
	dir := filepath.Clean(startDir)
	for {
		cand := filepath.Join(dir, relBinary)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

type diagFlightCall struct {
	wg  sync.WaitGroup
	out string
}

type diagFlightGroup struct {
	mu     sync.Mutex
	calls  map[string]*diagFlightCall
	joined atomic.Int32
}

func (g *diagFlightGroup) do(key string, fn func() string) string {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*diagFlightCall)
	}
	if c, ok := g.calls[key]; ok {
		g.joined.Add(1)
		g.mu.Unlock()
		c.wg.Wait()
		return c.out
	}
	c := &diagFlightCall{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	c.out = fn()
	c.wg.Done()

	g.mu.Lock()
	delete(g.calls, key)
	g.mu.Unlock()
	return c.out
}

var (
	postEditDiagFlight diagFlightGroup
	diagScratchMu      sync.Mutex
	diagScratchDir     string
)

func sharedDiagnosticsTmpDir() (string, error) {
	base := strings.TrimSpace(os.Getenv("GOTMPDIR"))
	diagScratchMu.Lock()
	defer diagScratchMu.Unlock()
	if diagScratchDir != "" {
		if info, err := os.Stat(diagScratchDir); err == nil && info.IsDir() {
			if base == "" || strings.HasPrefix(diagScratchDir, filepath.Clean(base)+string(filepath.Separator)) || diagScratchDir == filepath.Clean(base) {
				return diagScratchDir, nil
			}
		}
	}
	dir, err := os.MkdirTemp(base, "buckley-diagnostics-")
	if err != nil {
		return "", fmt.Errorf("create scratch directory: %w", err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve scratch directory: %w", err)
	}
	diagScratchDir = abs
	return diagScratchDir, nil
}

func syntaxDiagnosticsForGoFile(absPath string) string {
	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, absPath, nil, 0)
	if err == nil {
		return ""
	}
	return boundDiagnostics(err.Error(), int64(len(err.Error())))
}

func syntaxDiagnosticsForFile(absPath string) string {
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
		return ""
	}
	data, err := os.ReadFile(absPath)
	if err != nil || len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return ""
	}
	diag := overlay.SyntaxDiagnostics(filepath.Base(absPath), data)
	if diag == "" {
		return ""
	}
	diag = appendDiagnosticSourceContext(diag, absPath)
	return boundDiagnostics(diag, int64(len(diag)))
}

func appendDiagnosticSourceContext(diagText, absPath string) string {
	if diagText == "" || len(diagText) >= postEditDiagnosticsMaxBytes-180 {
		return diagText
	}
	targetPath, lineNum := parseFirstDiagnosticLocation(diagText, absPath)
	if targetPath == "" || lineNum <= 0 {
		return diagText
	}
	info, err := os.Stat(targetPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 1<<20 {
		return diagText
	}
	data, err := os.ReadFile(targetPath)
	if err != nil || len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return diagText
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if lineNum > len(lines) {
		return diagText
	}
	start := max(1, lineNum-3)
	end := min(len(lines), lineNum+3)
	var b strings.Builder
	b.Grow(len(diagText) + 256)
	b.WriteString(diagText)
	fmt.Fprintf(&b, "\n\nContext around %s:%d:\n", filepath.Base(targetPath), lineNum)
	for ln := start; ln <= end; ln++ {
		marker := "    "
		if ln == lineNum {
			marker = ">>> "
		}
		line := lines[ln-1]
		if len(line) > 140 {
			cut := 140
			for cut > 0 && !utf8.ValidString(line[:cut]) {
				cut--
			}
			line = line[:cut] + "..."
		}
		fmt.Fprintf(&b, "%s%4d: %s\n", marker, ln, line)
	}
	return strings.TrimRight(b.String(), "\n")
}

func parseFirstDiagnosticLocation(diagText, absPath string) (string, int) {
	baseDir := filepath.Dir(absPath)
	editedBase := filepath.Base(absPath)
	for _, rawLine := range strings.Split(diagText, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		firstToken := line
		if sp := strings.IndexAny(firstToken, " \t"); sp >= 0 {
			firstToken = firstToken[:sp]
		}
		if open := strings.IndexByte(firstToken, '('); open > 0 {
			if closeRel := strings.IndexByte(firstToken[open+1:], ')'); closeRel > 0 {
				rawFile := strings.TrimSpace(firstToken[:open])
				coords := strings.Split(firstToken[open+1:open+1+closeRel], ",")
				if len(coords) >= 1 {
					if ln, err := strconv.Atoi(strings.TrimSpace(coords[0])); err == nil && ln > 0 && rawFile != "" {
						base := filepath.Base(rawFile)
						if base == editedBase {
							return absPath, ln
						}
						if !strings.Contains(rawFile, "..") {
							candidate := filepath.Join(baseDir, base)
							if info, serr := os.Stat(candidate); serr == nil && info.Mode().IsRegular() {
								return candidate, ln
							}
						}
					}
				}
			}
		}
		parts := strings.Split(firstToken, ":")
		for idx := 0; idx+1 < len(parts); idx++ {
			ln, err := strconv.Atoi(parts[idx+1])
			if err != nil || ln <= 0 {
				continue
			}
			rawFile := strings.TrimSpace(strings.Join(parts[:idx+1], ":"))
			if rawFile == "" {
				continue
			}
			base := filepath.Base(rawFile)
			if base == editedBase {
				return absPath, ln
			}
			if !strings.Contains(rawFile, "..") {
				candidate := filepath.Join(baseDir, base)
				if info, serr := os.Stat(candidate); serr == nil && info.Mode().IsRegular() {
					return candidate, ln
				}
			}
		}
	}
	return "", 0
}

// findGoModDir walks up from dir looking for the nearest go.mod, returning
// its directory or "" when none is found.
func findGoModDir(dir string) string {
	dir = filepath.Clean(dir)
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func boundDiagnostics(text string, total int64) string {
	text = strings.ToValidUTF8(text, "�")
	if total <= postEditDiagnosticsMaxBytes && len(text) <= postEditDiagnosticsMaxBytes {
		return text
	}
	marker := fmt.Sprintf("\n... (truncated, %d bytes total)", total)
	keep := min(len(text), postEditDiagnosticsMaxBytes-len(marker))
	for keep > 0 && !utf8.ValidString(text[:keep]) {
		keep--
	}
	return text[:keep] + marker
}
