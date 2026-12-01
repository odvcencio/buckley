// Package jobrunner defines the versioned job specification, least-privilege
// database role policy, and ephemeral single-execution runner for isolated
// Buckley job pods (ADR-0014).
package jobrunner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// SchemaVersion is the canonical schema identifier for JobDocument manifests.
	SchemaVersion = "buckley.job/v1"

	// ResultSchemaVersion is the canonical schema identifier for JobResult manifests.
	ResultSchemaVersion = "buckley.job.result/v1"

	// RoleRunner is the only permitted execution role in a JobDocument.
	RoleRunner = "runner"

	// MaxJobDocumentBytes bounds job manifest reads to prevent unbounded allocation.
	MaxJobDocumentBytes = 4 << 20

	maxJobIDLength = 128
)

// ErrInvalidJobDocument indicates a job manifest failed fail-closed validation.
var ErrInvalidJobDocument = errors.New("invalid job document")

// JobKind enumerates the supported ephemeral job types.
type JobKind string

const (
	JobReview         JobKind = "review"
	JobReviewFollowup JobKind = "review_followup"
	JobIndexRepo      JobKind = "index_repo"
	JobGoalTask       JobKind = "goal_task"
)

// Valid reports whether k is a recognized JobKind.
func (k JobKind) Valid() bool {
	switch k {
	case JobReview, JobReviewFollowup, JobIndexRepo, JobGoalTask:
		return true
	default:
		return false
	}
}

// JobStatus enumerates terminal outcomes for an ephemeral job run.
type JobStatus string

const (
	StatusSucceeded JobStatus = "succeeded"
	StatusFailed    JobStatus = "failed"
	StatusCanceled  JobStatus = "canceled"
	StatusTimedOut  JobStatus = "timed_out"
)

// Valid reports whether s is a recognized JobStatus.
func (s JobStatus) Valid() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusCanceled, StatusTimedOut:
		return true
	default:
		return false
	}
}

// JobDocument is the versioned input contract passed to an ephemeral runner.
type JobDocument struct {
	Schema         string            `json:"schema" yaml:"schema"`
	JobID          string            `json:"job_id" yaml:"job_id"`
	Kind           JobKind           `json:"kind" yaml:"kind"`
	Repository     string            `json:"repository,omitempty" yaml:"repository,omitempty"`
	Workspace      string            `json:"workspace,omitempty" yaml:"workspace,omitempty"`
	PRNumber       int               `json:"pr_number,omitempty" yaml:"pr_number,omitempty"`
	BaseSHA        string            `json:"base_sha,omitempty" yaml:"base_sha,omitempty"`
	HeadSHA        string            `json:"head_sha,omitempty" yaml:"head_sha,omitempty"`
	Prompt         string            `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty" yaml:"timeout_seconds,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Role           string            `json:"role" yaml:"role"`
}

// JobResult is the structured output manifest written atomically before exit.
type JobResult struct {
	Schema     string    `json:"schema"`
	JobID      string    `json:"job_id"`
	Kind       JobKind   `json:"kind"`
	Status     JobStatus `json:"status"`
	ExitCode   int       `json:"exit_code"`
	Summary    string    `json:"summary,omitempty"`
	Artifacts  []string  `json:"artifacts,omitempty"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	DurationMS int64     `json:"duration_ms"`
}

// ValidateJobDocument validates a JobDocument fail-closed.
func ValidateJobDocument(doc JobDocument) error {
	if doc.Schema != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema %q (expected %q)", ErrInvalidJobDocument, doc.Schema, SchemaVersion)
	}
	if err := validateJobID(doc.JobID); err != nil {
		return err
	}
	if !doc.Kind.Valid() {
		return fmt.Errorf("%w: unsupported job kind %q", ErrInvalidJobDocument, doc.Kind)
	}
	if doc.Role != RoleRunner {
		return fmt.Errorf("%w: role must be %q, got %q", ErrInvalidJobDocument, RoleRunner, doc.Role)
	}
	if doc.PRNumber < 0 {
		return fmt.Errorf("%w: pr_number must be non-negative, got %d", ErrInvalidJobDocument, doc.PRNumber)
	}
	if doc.TimeoutSeconds < 0 {
		return fmt.Errorf("%w: timeout_seconds must be non-negative, got %d", ErrInvalidJobDocument, doc.TimeoutSeconds)
	}
	if doc.Workspace != "" {
		if err := validateWorkspacePath(doc.Workspace); err != nil {
			return err
		}
	}
	if doc.Repository != "" {
		if err := validateRepositoryRef(doc.Repository); err != nil {
			return err
		}
	}
	if doc.BaseSHA != "" {
		if err := validateGitRef("base_sha", doc.BaseSHA); err != nil {
			return err
		}
	}
	if doc.HeadSHA != "" {
		if err := validateGitRef("head_sha", doc.HeadSHA); err != nil {
			return err
		}
	}
	return nil
}

func validateJobID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: job_id is required", ErrInvalidJobDocument)
	}
	if strings.TrimSpace(id) != id {
		return fmt.Errorf("%w: job_id must not contain leading or trailing whitespace", ErrInvalidJobDocument)
	}
	if len(id) > maxJobIDLength {
		return fmt.Errorf("%w: job_id exceeds max length %d", ErrInvalidJobDocument, maxJobIDLength)
	}
	if strings.Contains(id, "..") || strings.ContainsAny(id, "/\\\x00 \t\r\n") {
		return fmt.Errorf("%w: job_id %q contains forbidden characters", ErrInvalidJobDocument, id)
	}
	return nil
}

func validateWorkspacePath(p string) error {
	if strings.ContainsRune(p, '\x00') {
		return fmt.Errorf("%w: workspace contains NUL byte", ErrInvalidJobDocument)
	}
	if containsTraversalSegment(p) {
		return fmt.Errorf("%w: workspace %q contains path traversal", ErrInvalidJobDocument, p)
	}
	cleaned := filepath.Clean(p)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: workspace %q escapes base path", ErrInvalidJobDocument, p)
	}
	return nil
}

func validateRepositoryRef(repo string) error {
	if strings.ContainsRune(repo, '\x00') {
		return fmt.Errorf("%w: repository contains NUL byte", ErrInvalidJobDocument)
	}
	lower := strings.ToLower(strings.TrimSpace(repo))
	if strings.HasPrefix(lower, "file:") {
		return fmt.Errorf("%w: repository %q must not use file scheme", ErrInvalidJobDocument, repo)
	}
	if strings.HasPrefix(repo, "/") || strings.HasPrefix(repo, "\\") {
		return fmt.Errorf("%w: repository %q must not be an absolute path", ErrInvalidJobDocument, repo)
	}
	if containsTraversalSegment(repo) {
		return fmt.Errorf("%w: repository %q contains path traversal", ErrInvalidJobDocument, repo)
	}
	return nil
}

func validateGitRef(field, ref string) error {
	if strings.ContainsAny(ref, " \t\r\n\x00") || strings.Contains(ref, "..") || strings.HasPrefix(ref, "-") {
		return fmt.Errorf("%w: %s %q is invalid", ErrInvalidJobDocument, field, ref)
	}
	return nil
}

func containsTraversalSegment(raw string) bool {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// ParseJobDocument decodes JSON bytes into a JobDocument and validates it.
func ParseJobDocument(data []byte) (JobDocument, error) {
	if len(data) == 0 {
		return JobDocument{}, fmt.Errorf("%w: empty job document", ErrInvalidJobDocument)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var doc JobDocument
	if err := dec.Decode(&doc); err != nil {
		return JobDocument{}, fmt.Errorf("%w: decode json: %v", ErrInvalidJobDocument, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return JobDocument{}, fmt.Errorf("%w: unexpected trailing data after JSON object", ErrInvalidJobDocument)
	}
	if err := ValidateJobDocument(doc); err != nil {
		return JobDocument{}, err
	}
	return doc, nil
}

// LoadJobDocumentFromReader reads a bounded JSON JobDocument from r and validates it.
func LoadJobDocumentFromReader(r io.Reader) (JobDocument, error) {
	if r == nil {
		return JobDocument{}, fmt.Errorf("%w: nil reader", ErrInvalidJobDocument)
	}
	limited := io.LimitReader(r, MaxJobDocumentBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return JobDocument{}, fmt.Errorf("read job document: %w", err)
	}
	if len(data) > MaxJobDocumentBytes {
		return JobDocument{}, fmt.Errorf("%w: document exceeds %d bytes", ErrInvalidJobDocument, MaxJobDocumentBytes)
	}
	return ParseJobDocument(data)
}

// LoadJobDocument reads and validates a JSON JobDocument from disk.
func LoadJobDocument(path string) (JobDocument, error) {
	if strings.TrimSpace(path) == "" {
		return JobDocument{}, fmt.Errorf("%w: job file path is required", ErrInvalidJobDocument)
	}
	f, err := os.Open(path)
	if err != nil {
		return JobDocument{}, fmt.Errorf("open job document %s: %w", path, err)
	}
	defer f.Close()
	return LoadJobDocumentFromReader(f)
}
