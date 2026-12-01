package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestOneShotStreamDraft_RecoversOnlyPublicText(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var log bytes.Buffer
	run := &oneShotDrafts{log: &log}
	ctx := context.WithValue(context.Background(), oneShotDraftKey{}, run)
	req := model.ChatRequest{Model: "anthropic/claude-opus-5-5", Route: model.ModelRoute{ProviderID: "anthropic"}}
	chunks := make(chan model.StreamChunk, 1)
	errs := make(chan error, 1)
	chunks <- model.StreamChunk{Choices: []model.StreamChoice{{Delta: model.MessageDelta{Content: "just the answer", Reasoning: "private thought", ToolCalls: []model.ToolCallDelta{{Index: 0, Function: &model.FunctionCallDelta{Arguments: "private argument"}}}}}}}
	close(chunks)
	close(errs)
	turn, err := drainACPStreamTurn(ctx, req, chunks, errs, nil, true)
	if err != nil || len(run.paths) != 1 {
		t.Fatalf("turn=%v err=%v paths=%v", turn.FinishReason, err, run.paths)
	}
	info, err := os.Stat(run.paths[0])
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("draft permissions=%v err=%v", info, err)
	}
	text, err := run.failed("", context.Canceled)
	var partial *partialStreamTurnError
	if text != "just the answer" || !errors.As(err, &partial) || !errors.Is(err, context.Canceled) {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if strings.Contains(log.String(), "private") || !strings.Contains(log.String(), run.paths[0]) {
		t.Fatalf("log=%q", log.String())
	}
	run.delivered()
	if _, err := os.Stat(run.paths[0]); !os.IsNotExist(err) {
		t.Fatalf("delivered draft remains: %v", err)
	}
}
