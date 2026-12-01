package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"m31labs.dev/buckley/pkg/model"
)

// A foreground one-shot buffers delivery until the agent has accepted its
// final response. Spool only visible text so a killed process leaves something
// readable without disclosing signed thinking or unfinished tool arguments.
type oneShotDrafts struct {
	log   io.Writer
	paths []string
}

type oneShotDraftKey struct{}

type oneShotStreamDraft struct {
	run        *oneShotDrafts
	file       *os.File
	failed     bool
	bytes      int
	lastReport time.Time
}

func newOneShotStreamDraft(ctx context.Context, provider string) *oneShotStreamDraft {
	run, _ := ctx.Value(oneShotDraftKey{}).(*oneShotDrafts)
	if run == nil || provider != "anthropic" {
		return nil
	}
	return &oneShotStreamDraft{run: run}
}

func (d *oneShotStreamDraft) observe(chunk model.StreamChunk) {
	if d == nil || d.failed {
		return
	}
	for _, choice := range chunk.Choices {
		if choice.Delta.Content == "" {
			continue
		}
		if d.file == nil {
			file, err := os.CreateTemp("", "buckley-answer-*.txt")
			if err != nil {
				d.warn(err)
				return
			}
			d.file = file
			d.run.paths = append(d.run.paths, file.Name())
			if !quietMode {
				fmt.Fprintf(d.run.log, "In-flight answer: %s\n", file.Name())
			}
		}
		n, err := d.file.WriteString(choice.Delta.Content)
		d.bytes += n
		if err != nil {
			d.warn(err)
			return
		}
	}
	// Heartbeats count as a live connection even when the provider exposes
	// no reasoning or public text. Do not estimate generated tokens from them.
	if !quietMode && (d.lastReport.IsZero() || time.Since(d.lastReport) >= 30*time.Second) {
		fmt.Fprintf(d.run.log, "Anthropic stream active: response=%s public_bytes=%d\n", chunk.ID, d.bytes)
		d.lastReport = time.Now()
	}
}

func (d *oneShotStreamDraft) warn(err error) {
	d.failed = true
	fmt.Fprintf(d.run.log, "Could not checkpoint in-flight answer: %v\n", err)
}

func (d *oneShotStreamDraft) close() {
	if d != nil && d.file != nil {
		if err := d.file.Close(); err != nil {
			d.warn(err)
		}
	}
}

func (r *oneShotDrafts) failed(text string, err error) (string, error) {
	for _, path := range r.paths {
		fmt.Fprintf(r.log, "Retained incomplete answer: %s\n", path)
	}
	if len(r.paths) == 0 || text != "" || !isContextCancellationError(err) {
		return text, err
	}
	// A plain cancellation can race the controller between rounds. Recover
	// the latest single attempt without stitching together competing answers.
	data, readErr := os.ReadFile(r.paths[len(r.paths)-1])
	if readErr != nil || len(data) == 0 {
		return text, err
	}
	text = string(data)
	return text, &partialStreamTurnError{cause: err, text: text}
}

func (r *oneShotDrafts) delivered() {
	for _, path := range r.paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(r.log, "Could not remove delivered draft %s: %v\n", path, err)
		}
	}
}
