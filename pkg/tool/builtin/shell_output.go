package builtin

import (
	"context"
	"io"
	"os"

	"m31labs.dev/buckley/pkg/evidence"
)

const (
	maxShellEvidenceBytes        = 32 << 20
	maxShellEvidencePreviewBytes = 8 << 10
)

type shellOutputCapture struct {
	preview *limitedBuffer
	retain  bool
	spool   *os.File
	written int64
	err     error
}

func (s *shellOutputCapture) Write(p []byte) (int, error) {
	if s.retain && s.err == nil && s.preview.max > 0 && len(p) > s.preview.max-s.preview.buf.Len() {
		if s.spool == nil {
			s.spool, s.err = os.CreateTemp("", "buckley-shell-output-*.log")
			if s.err == nil {
				s.writeSpool(s.preview.buf.Bytes())
			}
		}
		if s.err == nil {
			s.writeSpool(p)
		}
	}
	return s.preview.Write(p)
}

func (s *shellOutputCapture) writeSpool(p []byte) {
	remaining := maxShellEvidenceBytes - s.written
	if remaining <= 0 {
		return
	}
	p = p[:min(int64(len(p)), remaining)]
	n, err := s.spool.Write(p)
	s.written += int64(n)
	s.err = err
}

func (s *shellOutputCapture) record(ctx context.Context, scope evidence.CommandOutputScope, stream string, data map[string]any) {
	if !s.preview.Truncated() {
		return
	}
	seen := s.preview.TotalBytes()
	retained := int64(s.preview.buf.Len())
	data[stream+"_truncated"] = true
	data[stream+"_bytes"] = seen
	if s.spool != nil && s.written > retained {
		body := make([]byte, s.written)
		_, err := io.ReadFull(io.NewSectionReader(s.spool, 0, s.written), body)
		if err == nil {
			var object evidence.Object
			object, err = scope.Store.Put(ctx, evidence.Object{
				Kind:       evidence.KindCommandOutput,
				MediaType:  "application/octet-stream",
				InlineBody: body,
				Metadata: map[string]any{
					evidence.MetaSessionID: scope.SessionID,
					evidence.MetaRunID:     scope.RunID,
					evidence.MetaTaskID:    scope.TaskID,
					"stream":               stream,
				},
			})
			if err == nil {
				retained = int64(len(body))
				data[stream+"_evidence_id"] = object.ID
			}
		}
		if err != nil {
			data[stream+"_retention_error"] = "could not store captured command output"
		}
	}
	if s.err != nil {
		data[stream+"_retention_error"] = "could not write the complete command output spool"
	}
	data[stream+"_retained_bytes"] = retained
	data[stream+"_omitted_bytes"] = seen - retained
}

func (s *shellOutputCapture) close() {
	if s.spool != nil {
		_ = s.spool.Close()
		_ = os.Remove(s.spool.Name())
	}
}
