//go:build buckley_slim

package dapr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"m31labs.dev/buckley/pkg/durability"
)

const (
	GoalWorkflowV1             = "buckley.goal.v1"
	GoalWorkflowV2             = "buckley.goal.v2"
	GoalWorkflowV3             = "buckley.goal.v3"
	GoalWorkflowV4             = "buckley.goal.v4"
	GoalWorkflowV5             = "buckley.goal.v5"
	TaskWorkflowV1             = "buckley.task.v1"
	TaskWorkflowV2             = "buckley.task.v2"
	TaskWorkflowV3             = "buckley.task.v3"
	TaskWorkflowV4             = "buckley.task.v4"
	ActivityResumeSeed         = "buckley.resume_seed.v1"
	ActivityNextTask           = "buckley.next_task.v1"
	ActivityNextBatch          = "buckley.next_batch.v1"
	ActivityNextBatchV2        = "buckley.next_batch.v2"
	ActivityRunTurn            = "buckley.run_turn.v1"
	ActivityRunTurnV2          = "buckley.run_turn.v2"
	ActivityRunTurnV3          = "buckley.run_turn.v3"
	ActivityRecordApprovalWait = "buckley.record_approval_wait.v1"
	ActivityResolveApproval    = "buckley.resolve_approval.v1"
	ActivityFinalizeGoal       = "buckley.finalize_goal.v1"
	ActivityRecordRetryWaiting = "buckley.record_retry_waiting.v1"
	ActivityWakeRetry          = "buckley.wake_retry.v1"
	ActivityWakeRetryV2        = "buckley.wake_retry.v2"
	ActivityResolveRetry       = "buckley.resolve_retry.v1"
)

const (
	DefaultEndpoint = "localhost:50001"
	DefaultAppID    = "buckley"
)

var errDaprUnsupported = errors.New("dapr: built with -tags buckley_slim without Dapr support; rebuild without buckley_slim")

// Backend is the stub Dapr backend used in buckley_slim builds.
type Backend struct{}

// Config mirrors the full build's Dapr connection configuration.
type Config struct {
	Endpoint      string `yaml:"endpoint"`
	AppID         string `yaml:"app_id"`
	APIToken      string `yaml:"api_token"`
	TLSCertFile   string `yaml:"tls_cert_file"`
	TLSKeyFile    string `yaml:"tls_key_file"`
	TLSCAFile     string `yaml:"tls_ca_file"`
	TLSServerName string `yaml:"tls_server_name"`
	Insecure      bool   `yaml:"insecure"`
}

// Option customizes a Backend created via New.
type Option func(*Config)

// WorkflowStateError reports invalid workflow metadata state.
type WorkflowStateError struct {
	InstanceID string
	Reason     string
}

func (e *WorkflowStateError) Error() string {
	return fmt.Sprintf("dapr: workflow %s has invalid state: %s", e.InstanceID, e.Reason)
}

func ResolveEndpoint(configured string) string {
	if ep := strings.TrimSpace(configured); ep != "" {
		return ep
	}
	if ep := strings.TrimSpace(os.Getenv("DAPR_GRPC_ENDPOINT")); ep != "" {
		return ep
	}
	return DefaultEndpoint
}

func ResolveAppID(configured string) string {
	if id := strings.TrimSpace(configured); id != "" {
		return id
	}
	if id := strings.TrimSpace(os.Getenv("DAPR_APP_ID")); id != "" {
		return id
	}
	return DefaultAppID
}

func ResolveAPIToken(configured string) string {
	if token := strings.TrimSpace(configured); token != "" {
		return token
	}
	return strings.TrimSpace(os.Getenv("DAPR_API_TOKEN"))
}

func InstanceIDForRun(runID string) string {
	return "goal-" + runID
}

func InstanceIDForRunGeneration(runID string, generation int) string {
	root := InstanceIDForRun(runID)
	if generation <= 0 {
		return root
	}
	return fmt.Sprintf("%s::resume::%d", root, generation)
}

func New(endpoint string, opts ...Option) (*Backend, error) {
	return nil, errDaprUnsupported
}

func NewWithConfig(cfg Config) (*Backend, error) {
	return nil, errDaprUnsupported
}

func (b *Backend) Health(ctx context.Context) error { return errDaprUnsupported }
func (b *Backend) StartWorker(ctx context.Context, runner durability.TaskRunner) error {
	return errDaprUnsupported
}
func (b *Backend) StartGoal(ctx context.Context, start durability.GoalStart) (string, error) {
	return "", errDaprUnsupported
}
func (b *Backend) WaitForGoal(ctx context.Context, instanceID string) (durability.GoalStatus, error) {
	return durability.GoalStatus{}, errDaprUnsupported
}
func (b *Backend) RaiseApproval(ctx context.Context, workflowInstanceID string, decision durability.ApprovalDecision) error {
	return errDaprUnsupported
}
func (b *Backend) Close() error { return nil }

var _ durability.Backend = (*Backend)(nil)
