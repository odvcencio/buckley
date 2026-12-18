package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// SetEditorRead routes workspace reads through an editor after path checks.
// Configure before publishing the tool. Scoped and overlay reads stay local.
func (t *ReadFileTool) SetEditorRead(fn func(context.Context, string) (string, error)) {
	t.editorRead = fn
}

func (t *ReadFileTool) readSnapshot(ctx context.Context, path string, limit int64) (string, int64, bool, error) {
	if t.editorRead == nil || t.overlaySession != nil || t.sourceScope != nil || t.inReadRoot(path) {
		return readFileSnapshot(path, limit)
	}
	text, err := t.editorRead(ctx, path)
	if err != nil {
		return "", 0, false, err
	}
	size := int64(len(text))
	if size > limit {
		// Never page the on-disk file for an oversized editor buffer.
		return "", size, false, fmt.Errorf("editor buffer exceeds snapshot limit %d", limit)
	}
	return text, size, false, nil
}

// SetEditorWrite supplies the editor's text writer. Configure before publishing
// the tool. The existing edit guard, path and content checks still run first.
func (t *WriteFileTool) SetEditorWrite(fn func(context.Context, string, string) error) {
	t.editorWrite = fn
}

func (t *WriteFileTool) writeContent(ctx context.Context, path, content string) error {
	if t.editorWrite != nil && t.overlaySession == nil {
		return t.editorWrite(ctx, path, content)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}
	return writeMutationFile(path, content, 0644)
}
