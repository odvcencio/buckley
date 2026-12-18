package builtin

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"m31labs.dev/buckley/pkg/language"
)

func goDocumentDiagnostics(parent context.Context, root, path string) (string, bool) {
	ctx, cancel := context.WithTimeout(parent, postEditDiagnosticsTimeout/2)
	defer cancel()
	content, err := (&workDirAware{}).readMutationFile(path)
	if err != nil {
		return "", false
	}
	_, reports, closeServer, err := openGoDocument(ctx, root, language.FileURI(path), content)
	if err != nil {
		return "", false
	}
	defer closeServer()
	select {
	case <-ctx.Done():
		return "", false
	case diagnostics := <-reports:
		var out strings.Builder
		for _, d := range diagnostics {
			p := d.Range.Start
			fmt.Fprintf(&out, "%s:%d:%d: %s\n", filepath.Base(path), p.Line+1, p.Character+1, d.Message)
		}
		return boundDiagnostics(strings.TrimSpace(out.String()), int64(out.Len())), true
	}
}
