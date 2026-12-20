package orchestrator

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/gts"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/personality"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/tool"
)

// Orchestrator manages the complete feature development workflow
type Orchestrator struct {
	planner          *Planner
	commitGenerator  *CommitGenerator
	prCreator        *PRCreator
	store            *storage.Store
	modelClient      ModelClient
	toolRegistry     *tool.Registry
	config           *config.Config
	workflow         *WorkflowManager
	batchCoordinator *BatchCoordinator
	engine           *rules.Engine
	gtsPipeline      *gts.Pipeline
	resolver         *model.Resolver
	reviewRecorder   ReviewRecorder

	mu sync.Mutex

	currentPlan *Plan
	executor    *Executor
	cancelPlan  context.CancelFunc
}

func (o *Orchestrator) SetReviewRecorder(recorder ReviewRecorder) {
	o.mu.Lock()
	o.reviewRecorder = recorder
	executor := o.executor
	o.mu.Unlock()
	if executor != nil {
		executor.setReviewRecorder(recorder)
	}
}

// GetWorkflow returns the workflow manager
func (o *Orchestrator) GetWorkflow() *WorkflowManager {
	if o == nil {
		return nil
	}
	return o.workflow
}

// GTSPipeline returns the GTS context pipeline, if configured.
func (o *Orchestrator) GTSPipeline() *gts.Pipeline {
	if o == nil {
		return nil
	}
	return o.gtsPipeline
}

// enrichWithGTS runs the GTS context pipeline and formats the results as a
// markdown section suitable for appending to an LLM prompt. Returns an empty
// string when the pipeline is nil or enrichment fails.
func (o *Orchestrator) enrichWithGTS(ctx context.Context, taskType string, files []string) string {
	if o == nil || o.gtsPipeline == nil {
		return ""
	}

	facts := rules.GTSFacts{
		TaskType:  taskType,
		FileCount: len(files),
	}

	enrichment, err := o.gtsPipeline.Enrich(ctx, facts, files)
	if err != nil || enrichment == nil {
		return ""
	}

	return formatEnrichment(enrichment)
}

// formatEnrichment converts a ContextEnrichment into a markdown section.
func formatEnrichment(e *gts.ContextEnrichment) string {
	if e == nil {
		return ""
	}

	var b strings.Builder

	if len(e.Map) > 0 {
		b.WriteString("## Code Intelligence\n\n")
		b.WriteString("### File Structure\n")
		for _, m := range e.Map {
			b.WriteString(fmt.Sprintf("- **%s**", m.File))
			if len(m.Symbols) > 0 {
				names := make([]string, 0, len(m.Symbols))
				for _, s := range m.Symbols {
					names = append(names, fmt.Sprintf("%s (%s)", s.Name, s.Kind))
				}
				b.WriteString(": " + strings.Join(names, ", "))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	if e.Scope != nil && len(e.Scope.InScope) > 0 {
		b.WriteString("### Scope\n")
		b.WriteString(fmt.Sprintf("At %s:%d:\n", e.Scope.File, e.Scope.Line))
		for _, s := range e.Scope.InScope {
			b.WriteString(fmt.Sprintf("- %s (%s) at %s:%d\n", s.Name, s.Kind, s.File, s.Line))
		}
		b.WriteString("\n")
	}

	if e.Callgraph != nil && len(e.Callgraph.Edges) > 0 {
		b.WriteString("### Call Graph\n")
		b.WriteString(fmt.Sprintf("Root: %s (depth %d)\n", e.Callgraph.Root, e.Callgraph.Depth))
		for _, edge := range e.Callgraph.Edges {
			b.WriteString(fmt.Sprintf("- %s -> %s\n", edge.Caller, edge.Callee))
		}
		b.WriteString("\n")
	}

	if len(e.DeadCode) > 0 {
		b.WriteString("### Dead Code\n")
		for _, s := range e.DeadCode {
			b.WriteString(fmt.Sprintf("- %s (%s) at %s:%d\n", s.Name, s.Kind, s.File, s.Line))
		}
		b.WriteString("\n")
	}

	if len(e.Impact) > 0 {
		b.WriteString("### Impact\n")
		for _, s := range e.Impact {
			b.WriteString(fmt.Sprintf("- %s (%s) at %s:%d\n", s.Name, s.Kind, s.File, s.Line))
		}
		b.WriteString("\n")
	}

	if e.Degraded && b.Len() > 0 {
		b.WriteString("*Note: Code intelligence results may be incomplete (degraded mode).*\n\n")
	}

	return b.String()
}

// RefreshPersonaProvider propagates persona updates to planner/executor components.
func (o *Orchestrator) RefreshPersonaProvider(provider *personality.PersonaProvider) {
	if o == nil || provider == nil {
		return
	}
	if o.planner != nil {
		o.planner.SetPersonaProvider(provider)
	}
	o.mu.Lock()
	executor := o.executor
	o.mu.Unlock()
	if executor != nil {
		executor.SetPersonaProvider(provider)
	}
}

// NewOrchestrator creates a new orchestrator
func NewOrchestrator(store *storage.Store, mgr ModelClient, registry *tool.Registry, cfg *config.Config, workflow *WorkflowManager, planStore PlanStore, engine *rules.Engine, pipeline *gts.Pipeline) *Orchestrator {
	var batchCoordinator *BatchCoordinator
	if cfg != nil && cfg.Batch.Enabled {
		if bc, err := NewBatchCoordinator(cfg.Batch, workflow); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to initialize batch coordinator: %v\n", err)
		} else {
			batchCoordinator = bc
		}
	}

	// Build central model resolver with arbiter routing strategy.
	var resolver *model.Resolver
	if cfg != nil {
		resolver = model.NewResolver(engine, model.ResolverConfig{
			Planning:  cfg.Models.Planning,
			Execution: cfg.Models.Execution,
			Review:    cfg.Models.Review,
		}, mgr)
	}

	planner := NewPlanner(mgr, cfg, store, workflow, planStore)
	planner.SetResolver(resolver)

	return &Orchestrator{
		planner:          planner,
		commitGenerator:  NewCommitGenerator(mgr, cfg),
		prCreator:        NewPRCreator(mgr, cfg),
		store:            store,
		modelClient:      mgr,
		toolRegistry:     registry,
		config:           cfg,
		workflow:         workflow,
		batchCoordinator: batchCoordinator,
		engine:           engine,
		gtsPipeline:      pipeline,
		resolver:         resolver,
	}
}

// PlanFeature creates a feature plan
func (o *Orchestrator) PlanFeature(featureName, description string) (*Plan, error) {
	plan, err := o.planner.GeneratePlan(featureName, description)
	if err != nil {
		return nil, fmt.Errorf("failed to generate plan: %w", err)
	}

	if o.workflow != nil {
		o.workflow.EnrichPlan(plan)
	}

	// Save plan
	if err := o.planner.SavePlan(plan); err != nil {
		return nil, fmt.Errorf("failed to save plan: %w", err)
	}

	if o.workflow != nil {
		o.workflow.SendProgress(fmt.Sprintf("🗂️ Plan saved to docs/plans/%s.md", plan.ID))
	}

	o.mu.Lock()
	o.currentPlan = plan
	o.mu.Unlock()
	if o.workflow != nil {
		o.workflow.SetCurrentPlan(plan)
		o.workflow.EmitPlanSnapshot(plan, telemetry.EventPlanCreated)
	}
	return plan, nil
}

// LoadPlan loads an existing plan
func (o *Orchestrator) LoadPlan(planID string) (*Plan, error) {
	plan, err := o.planner.LoadPlan(planID)
	if err != nil {
		return nil, err
	}

	o.mu.Lock()
	o.currentPlan = plan
	o.mu.Unlock()
	if o.workflow != nil {
		o.workflow.SetCurrentPlan(plan)
		o.workflow.EmitPlanSnapshot(plan, telemetry.EventPlanUpdated)
	}
	return plan, nil
}

// ListPlans returns all available plans
func (o *Orchestrator) ListPlans() ([]Plan, error) {
	return o.planner.ListPlans()
}

// ExecutePlan executes the current plan
func (o *Orchestrator) ExecutePlan() error {
	o.mu.Lock()
	if o.currentPlan == nil {
		o.mu.Unlock()
		return fmt.Errorf("no plan loaded")
	}
	if o.cancelPlan != nil {
		o.cancelPlan()
	}
	ctx, cancel := context.WithCancel(context.Background())
	o.cancelPlan = cancel
	executor := NewExecutor(o.currentPlan, o.store, o.modelClient, o.toolRegistry, o.config, o.planner, o.workflow, o.batchCoordinator, o.engine)
	o.executor = executor
	executor.setReviewRecorder(o.reviewRecorder)
	executor.SetContext(ctx)
	executor.SetResolver(o.resolver)
	if o.gtsPipeline != nil && executor.builder != nil {
		executor.builder.SetEnricher(o.enrichWithGTS)
	}
	o.mu.Unlock()

	if err := executor.Execute(); err != nil {
		return fmt.Errorf("execution failed: %w", err)
	}

	return nil
}

// ExecuteTask executes a single task
func (o *Orchestrator) ExecuteTask(taskID string) error {
	o.mu.Lock()
	if o.currentPlan == nil {
		o.mu.Unlock()
		return fmt.Errorf("no plan loaded")
	}

	var task *Task
	for i := range o.currentPlan.Tasks {
		if o.currentPlan.Tasks[i].ID == taskID {
			task = &o.currentPlan.Tasks[i]
			break
		}
	}
	if task == nil {
		o.mu.Unlock()
		return fmt.Errorf("task %s not found", taskID)
	}

	executor := o.executor
	if executor == nil {
		ctx, cancel := context.WithCancel(context.Background())
		o.cancelPlan = cancel
		executor = NewExecutor(o.currentPlan, o.store, o.modelClient, o.toolRegistry, o.config, o.planner, o.workflow, o.batchCoordinator, o.engine)
		o.executor = executor
		executor.setReviewRecorder(o.reviewRecorder)
		executor.SetContext(ctx)
		executor.SetResolver(o.resolver)
		if o.gtsPipeline != nil && executor.builder != nil {
			executor.builder.SetEnricher(o.enrichWithGTS)
		}
	}
	o.mu.Unlock()

	return executor.executeTask(task)
}

// GenerateCommit generates a commit for a task
func (o *Orchestrator) GenerateCommit(taskID string) (*CommitInfo, error) {
	o.mu.Lock()
	plan := o.currentPlan
	o.mu.Unlock()
	if plan == nil {
		return nil, fmt.Errorf("no plan loaded")
	}

	// Find task
	var task *Task
	for i := range plan.Tasks {
		if plan.Tasks[i].ID == taskID {
			task = &plan.Tasks[i]
			break
		}
	}

	if task == nil {
		return nil, fmt.Errorf("task %s not found", taskID)
	}

	return o.commitGenerator.Generate(task)
}

// Cancel stops the current execution, if any.
func (o *Orchestrator) Cancel() {
	o.mu.Lock()
	cancel := o.cancelPlan
	executor := o.executor
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if executor != nil {
		executor.Cancel()
	}
}

// CreateCommit creates a commit for a task
func (o *Orchestrator) CreateCommit(taskID string) error {
	commit, err := o.GenerateCommit(taskID)
	if err != nil {
		return err
	}

	return o.commitGenerator.Commit(commit)
}

// CreatePR creates a pull request for the feature
func (o *Orchestrator) CreatePR() (*PRInfo, error) {
	o.mu.Lock()
	plan := o.currentPlan
	o.mu.Unlock()
	if plan == nil {
		return nil, fmt.Errorf("no plan loaded")
	}

	// Generate PR
	pr, err := o.prCreator.GeneratePR(plan)
	if err != nil {
		return nil, fmt.Errorf("failed to generate PR: %w", err)
	}

	// Create PR
	if err := o.prCreator.CreatePR(pr); err != nil {
		return nil, fmt.Errorf("failed to create PR: %w", err)
	}

	return pr, nil
}

// GetProgress returns execution progress
func (o *Orchestrator) GetProgress() (completed int, total int) {
	o.mu.Lock()
	executor := o.executor
	o.mu.Unlock()
	if executor == nil {
		return 0, 0
	}
	return executor.GetProgress()
}

// GetCurrentPlan returns the current plan
func (o *Orchestrator) GetCurrentPlan() *Plan {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.currentPlan
}

// HasPendingTasks returns whether there are tasks still in progress/pending
func (o *Orchestrator) HasPendingTasks() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.currentPlan == nil {
		return false
	}
	for _, task := range o.currentPlan.Tasks {
		if task.Status != TaskCompleted && task.Status != TaskSkipped {
			return true
		}
	}
	return false
}

// GetPlanStatus returns a summary of the plan status
func (o *Orchestrator) GetPlanStatus() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.currentPlan == nil {
		return "No active plan"
	}

	completed, total := 0, len(o.currentPlan.Tasks)
	for _, task := range o.currentPlan.Tasks {
		if task.Status == TaskCompleted {
			completed++
		}
	}

	return fmt.Sprintf("Plan: %s (%d/%d tasks completed)", o.currentPlan.FeatureName, completed, total)
}

// ResumeFeature resumes work on a feature
func (o *Orchestrator) ResumeFeature(planID string) error {
	return nil
}
