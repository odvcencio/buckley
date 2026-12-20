package tui

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/touch"
	"m31labs.dev/buckley/pkg/ui/widgets"
)

// TelemetryUIBridge forwards telemetry events to the TUI for sidebar updates.
type TelemetryUIBridge struct {
	hub         *telemetry.Hub
	app         *WidgetApp
	eventCh     <-chan telemetry.Event
	unsubscribe func()
	cancel      context.CancelFunc
	wg          sync.WaitGroup

	// State tracking for sidebar
	mu                 sync.Mutex
	currentTask        string
	taskProgress       int
	planTasks          []widgets.PlanTask
	runningTools       map[string]widgets.RunningTool
	activities         map[string]widgets.ActivityRecord
	activeTouches      map[string]touchEntry
	recentFiles        []string
	experimentID       string
	experiment         string
	experimentStatus   string
	experimentVariants map[string]widgets.ExperimentVariant
	rlmStatus          *widgets.RLMStatus
	rlmScratchpad      []widgets.RLMScratchpadEntry

	// detailBuilders accumulates AppendActivityOutput's incremental shell
	// output per running task ID. See telemetry_activity.go for why this
	// exists alongside activities[id].Detail.
	detailBuilders    map[string]*strings.Builder
	lastActivityFlush time.Time
}

type touchEntry struct {
	summary   widgets.TouchSummary
	expiresAt time.Time
	startedAt time.Time
}

const maxTouchEntries = 5
const maxRLMScratchpadEntries = 3

// NewTelemetryUIBridge creates a bridge from telemetry hub to TUI sidebar.
func NewTelemetryUIBridge(hub *telemetry.Hub, app *WidgetApp) *TelemetryUIBridge {
	eventCh, unsub := hub.Subscribe()
	return &TelemetryUIBridge{
		hub:                hub,
		app:                app,
		eventCh:            eventCh,
		unsubscribe:        unsub,
		runningTools:       make(map[string]widgets.RunningTool),
		activities:         make(map[string]widgets.ActivityRecord),
		activeTouches:      make(map[string]touchEntry),
		experimentVariants: make(map[string]widgets.ExperimentVariant),
		detailBuilders:     make(map[string]*strings.Builder),
	}
}

// Start begins forwarding telemetry events to the TUI.
func (b *TelemetryUIBridge) Start(ctx context.Context) {
	ctx, b.cancel = context.WithCancel(ctx)
	b.wg.Add(1)
	go b.forwardLoop(ctx)
}

// Stop ceases forwarding and cleans up subscriptions.
func (b *TelemetryUIBridge) Stop() {
	if b.cancel != nil {
		b.cancel()
	}
	if b.unsubscribe != nil {
		b.unsubscribe()
	}
	b.wg.Wait()
}

func (b *TelemetryUIBridge) forwardLoop(ctx context.Context) {
	defer b.wg.Done()

	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-b.eventCh:
			if !ok {
				return
			}
			b.handleEvent(event)
		}
	}
}

func (b *TelemetryUIBridge) handleEvent(event telemetry.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch event.Type {
	// Task events
	case telemetry.EventTaskStarted:
		b.handleTaskStarted(event)
	case telemetry.EventTaskCompleted:
		b.handleTaskCompleted(event)
	case telemetry.EventTaskFailed:
		b.handleTaskFailed(event)

	// Plan events
	case telemetry.EventPlanCreated, telemetry.EventPlanUpdated:
		b.handlePlanUpdate(event)

	// Builder events (running tools)
	case telemetry.EventBuilderStarted:
		b.addRunningTool(event.TaskID, "builder", "Building...")
	case telemetry.EventBuilderCompleted, telemetry.EventBuilderFailed:
		b.removeRunningTool(event.TaskID)

	// Shell events (running tools)
	case telemetry.EventShellCommandStarted:
		cmd := ""
		if data, ok := event.Data["command"].(string); ok {
			cmd = data
		}
		b.addRunningTool(event.TaskID, "shell", truncate(cmd, 30))
	case telemetry.EventShellCommandCompleted, telemetry.EventShellCommandFailed:
		b.removeRunningTool(event.TaskID)

	// Research events
	case telemetry.EventResearchStarted:
		query := ""
		if data, ok := event.Data["query"].(string); ok {
			query = data
		}
		b.addRunningTool("research", "research", truncate(query, 30))
	case telemetry.EventResearchCompleted, telemetry.EventResearchFailed:
		b.removeRunningTool("research")

	// Editor events (recent files)
	case telemetry.EventEditorApply, telemetry.EventEditorInline:
		for _, path := range extractPaths(event.Data) {
			b.addRecentFile(path)
		}

	// Tool events (active touches)
	case telemetry.EventToolStarted:
		b.handleToolActivity(event, widgets.ActivityRunning)
		b.handleToolStarted(event)
	case telemetry.EventToolCompleted, telemetry.EventToolFailed:
		status := widgets.ActivityCompleted
		if event.Type == telemetry.EventToolFailed {
			status = widgets.ActivityFailed
		}
		b.handleToolActivity(event, status)
		b.handleToolFinished(event)
	case telemetry.EventSubagentSpawned, telemetry.EventSubagentState:
		b.handleSubagentActivity(event)
		b.handleSubagentActive(event)
	case telemetry.EventSubagentCompleted, telemetry.EventSubagentFailed, telemetry.EventSubagentCancelled:
		b.handleSubagentActivity(event)
		b.removeRunningTool(event.TaskID)

	// Experiment events
	case telemetry.EventExperimentStarted:
		b.handleExperimentStarted(event)
	case telemetry.EventExperimentCompleted, telemetry.EventExperimentFailed:
		b.handleExperimentCompleted(event)
	case telemetry.EventExperimentVariantStarted:
		b.handleExperimentVariant(event, "running")
	case telemetry.EventExperimentVariantCompleted:
		b.handleExperimentVariant(event, "completed")
	case telemetry.EventExperimentVariantFailed:
		b.handleExperimentVariant(event, "failed")
	case telemetry.EventRLMIteration:
		b.handleRLMIteration(event)
	}
}

func (b *TelemetryUIBridge) handleSubagentActive(event telemetry.Event) {
	agentID := strings.TrimSpace(event.TaskID)
	if agentID == "" {
		agentID = getString(event.Data, "agent_id")
	}
	if agentID == "" {
		return
	}
	label := getString(event.Data, "agent")
	if label == "" {
		label = getString(event.Data, "provider")
	}
	if label == "" {
		label = "subagent"
	}
	state := getString(event.Data, "state")
	if state == "" {
		state = "running"
	}
	b.addRunningTool(agentID, "agent:"+label, truncate(state, 30))
}

func (b *TelemetryUIBridge) handleTaskStarted(event telemetry.Event) {
	name := event.TaskID
	if data, ok := event.Data["name"].(string); ok {
		name = data
	}
	b.currentTask = name
	b.taskProgress = 0
	b.updateTaskStatus(event.TaskID, widgets.TaskInProgress)
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) handleTaskCompleted(event telemetry.Event) {
	b.taskProgress = 100
	b.updateTaskStatus(event.TaskID, widgets.TaskCompleted)
	b.updateSidebarLocked()

	// Clear current task after a brief delay
	go func() {
		time.Sleep(500 * time.Millisecond)
		b.mu.Lock()
		if b.taskProgress == 100 {
			b.currentTask = ""
			b.taskProgress = 0
		}
		b.mu.Unlock()
		b.updateSidebar()
	}()
}

func (b *TelemetryUIBridge) handleTaskFailed(event telemetry.Event) {
	b.updateTaskStatus(event.TaskID, widgets.TaskFailed)
	b.currentTask = ""
	b.taskProgress = 0
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) handlePlanUpdate(event telemetry.Event) {
	// Extract tasks from plan data if available
	if tasks, ok := event.Data["tasks"].([]any); ok {
		b.planTasks = nil
		for _, t := range tasks {
			if task, ok := t.(map[string]any); ok {
				pt := widgets.PlanTask{
					Name:   getString(task, "name"),
					Status: widgets.TaskPending,
				}
				if status := getString(task, "status"); status != "" {
					switch status {
					case "completed", "done":
						pt.Status = widgets.TaskCompleted
					case "in_progress", "running":
						pt.Status = widgets.TaskInProgress
					case "failed":
						pt.Status = widgets.TaskFailed
					}
				}
				b.planTasks = append(b.planTasks, pt)
			}
		}
	}
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) updateTaskStatus(taskID string, status widgets.TaskStatus) {
	for i := range b.planTasks {
		if b.planTasks[i].Name == taskID {
			b.planTasks[i].Status = status
			break
		}
	}
}

func (b *TelemetryUIBridge) addRunningTool(id, toolType, desc string) {
	b.runningTools[id] = widgets.RunningTool{
		ID:      id,
		Name:    toolType,
		Command: desc,
	}
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) removeRunningTool(id string) {
	delete(b.runningTools, id)
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) addRecentFile(path string) {
	// Remove if already exists
	for i, f := range b.recentFiles {
		if f == path {
			b.recentFiles = append(b.recentFiles[:i], b.recentFiles[i+1:]...)
			break
		}
	}
	// Add to front
	b.recentFiles = append([]string{path}, b.recentFiles...)
	// Cap at 5
	if len(b.recentFiles) > 5 {
		b.recentFiles = b.recentFiles[:5]
	}
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) handleToolStarted(event telemetry.Event) {
	summary, expiresAt := touchSummaryFromEvent(event)
	toolName := getString(event.Data, "toolName")
	if summary.Path == "" {
		desc := getString(event.Data, "description")
		if desc == "" {
			desc = getString(event.Data, "command")
		}
		if toolName != "" && event.TaskID != "" {
			b.addRunningTool(event.TaskID, toolName, truncate(desc, 30))
		}
		return
	}
	if expiresAt.IsZero() {
		expiresAt = event.Timestamp.Add(touch.TTLForOperation(summary.Operation))
	}
	id := event.TaskID
	if id == "" {
		id = summary.Path + ":" + summary.Operation
	}
	b.activeTouches[id] = touchEntry{
		summary:   summary,
		expiresAt: expiresAt,
		startedAt: event.Timestamp,
	}
	if event.TaskID != "" {
		desc := getString(event.Data, "description")
		if desc == "" {
			desc = getString(event.Data, "command")
		}
		b.addRunningTool(event.TaskID, firstNonEmpty(toolName, summary.Operation, "tool"), truncate(desc, 30))
	}
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) handleToolFinished(event telemetry.Event) {
	if event.TaskID != "" {
		b.removeRunningTool(event.TaskID)
		delete(b.activeTouches, event.TaskID)
	} else {
		summary, _ := touchSummaryFromEvent(event)
		if summary.Path != "" {
			delete(b.activeTouches, summary.Path+":"+summary.Operation)
		}
	}
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) updateSidebar() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updateSidebarLocked()
}

// updateSidebarLocked publishes the current bridge state while b.mu is held.
func (b *TelemetryUIBridge) updateSidebarLocked() {
	// Convert running tools map to slice
	tools := make([]widgets.RunningTool, 0, len(b.runningTools))
	for _, t := range b.runningTools {
		tools = append(tools, t)
	}

	touches := b.collectTouches()
	experimentVariants := b.collectExperimentVariants()
	activities := b.collectActivities()

	if b.app == nil {
		return
	}

	// Post updates to app (thread-safe)
	b.app.SetCurrentTask(b.currentTask, b.taskProgress)
	b.app.SetPlanTasks(b.planTasks)
	b.app.SetRunningTools(tools)
	b.app.SetActiveTouches(touches)
	b.app.SetRLMStatus(b.rlmStatus, b.rlmScratchpad)
	b.app.SetActivities(activities)
	b.app.sidebar.SetExperiment(b.experiment, b.experimentStatus, experimentVariants)
	b.app.sidebar.SetRecentFiles(b.recentFiles)
	b.app.Refresh()
}

func (b *TelemetryUIBridge) handleRLMIteration(event telemetry.Event) {
	status := &widgets.RLMStatus{
		Iteration:     getInt(event.Data, "iteration"),
		MaxIterations: getInt(event.Data, "max_iterations"),
		TokensUsed:    getInt(event.Data, "tokens_used"),
		Summary:       getString(event.Data, "summary"),
	}
	if ready, ok := getBool(event.Data, "ready"); ok {
		status.Ready = ready
	}
	b.rlmStatus = status
	b.rlmScratchpad = parseRLMScratchpadEntries(event.Data["scratchpad"])
	if len(b.rlmScratchpad) > maxRLMScratchpadEntries {
		b.rlmScratchpad = b.rlmScratchpad[:maxRLMScratchpadEntries]
	}
	b.updateSidebarLocked()
}

// SetPlanTasks allows external code to set plan tasks directly.
func (b *TelemetryUIBridge) SetPlanTasks(tasks []widgets.PlanTask) {
	b.mu.Lock()
	b.planTasks = tasks
	b.mu.Unlock()
	b.updateSidebar()
}

// TaskProgress returns the current task progress (thread-safe).
func (b *TelemetryUIBridge) TaskProgress() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.taskProgress
}

// CurrentTask returns the current task name (thread-safe).
func (b *TelemetryUIBridge) CurrentTask() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.currentTask
}

func (b *TelemetryUIBridge) handleExperimentStarted(event telemetry.Event) {
	b.applyExperimentIdentity(event.Data)
	b.experimentStatus = experimentStatusFromData(event.Data, "running")
	b.experimentVariants = experimentVariantsFromData(event.Data["variants"])
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) applyExperimentIdentity(data map[string]any) {
	expID := getString(data, "experiment_id")
	expName := getString(data, "name")
	if expID != "" {
		b.experimentID = expID
	}
	if expName != "" {
		b.experiment = expName
	}
}

func experimentStatusFromData(data map[string]any, fallback string) string {
	status := getString(data, "status")
	if status == "" {
		return fallback
	}
	return status
}

func experimentVariantsFromData(raw any) map[string]widgets.ExperimentVariant {
	variants := make(map[string]widgets.ExperimentVariant)
	for _, item := range experimentVariantMaps(raw) {
		variant, ok := experimentVariantFromMap(item)
		if ok {
			variants[variant.ID] = variant
		}
	}
	return variants
}

func experimentVariantMaps(raw any) []map[string]any {
	switch list := raw.(type) {
	case []map[string]any:
		return append([]map[string]any(nil), list...)
	case []any:
		items := make([]map[string]any, 0, len(list))
		for _, entry := range list {
			item, ok := entry.(map[string]any)
			if ok {
				items = append(items, item)
			}
		}
		return items
	default:
		return nil
	}
}

func experimentVariantFromMap(item map[string]any) (widgets.ExperimentVariant, bool) {
	variantID := getString(item, "id")
	if variantID == "" {
		return widgets.ExperimentVariant{}, false
	}
	return widgets.ExperimentVariant{
		ID:      variantID,
		Name:    getString(item, "name"),
		ModelID: getString(item, "model"),
		Status:  "pending",
	}, true
}

func (b *TelemetryUIBridge) handleExperimentCompleted(event telemetry.Event) {
	expID := getString(event.Data, "experiment_id")
	if expID != "" && b.experimentID != "" && expID != b.experimentID {
		return
	}
	b.experimentStatus = experimentStatusFromData(event.Data, experimentCompletionStatus(event.Type))
	b.updateSidebarLocked()
}

func experimentCompletionStatus(eventType telemetry.EventType) string {
	if eventType == telemetry.EventExperimentFailed {
		return "failed"
	}
	return "completed"
}

func (b *TelemetryUIBridge) handleExperimentVariant(event telemetry.Event, status string) {
	expID := getString(event.Data, "experiment_id")
	if expID != "" && b.experimentID != "" && expID != b.experimentID {
		return
	}
	variantID := getString(event.Data, "variant_id")
	if variantID == "" {
		variantID = event.TaskID
	}
	if variantID == "" {
		return
	}
	current := b.experimentVariants[variantID]
	current.ID = variantID
	if current.Name == "" {
		current.Name = getString(event.Data, "variant")
	}
	if current.ModelID == "" {
		current.ModelID = getString(event.Data, "model_id")
	}
	current.Status = status
	if durationMs, ok := getNumber(event.Data, "duration_ms"); ok {
		current.DurationMs = durationMs
	}
	if cost, ok := getFloat(event.Data, "total_cost"); ok {
		current.TotalCost = cost
	}
	if tokens, ok := getNumber(event.Data, "prompt_tokens"); ok {
		current.PromptTokens = tokens
	}
	if tokens, ok := getNumber(event.Data, "completion_tokens"); ok {
		current.CompletionTokens = tokens
	}
	b.experimentVariants[variantID] = current
	b.updateSidebarLocked()
}

func (b *TelemetryUIBridge) collectExperimentVariants() []widgets.ExperimentVariant {
	if len(b.experimentVariants) == 0 {
		return nil
	}
	var variants []widgets.ExperimentVariant
	for _, variant := range b.experimentVariants {
		variants = append(variants, variant)
	}
	sort.Slice(variants, func(i, j int) bool {
		return strings.ToLower(variants[i].Name) < strings.ToLower(variants[j].Name)
	})
	return variants
}

// Helper functions

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}

func getString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func extractPaths(data map[string]any) []string {
	if data == nil {
		return nil
	}
	if path := getString(data, "path"); path != "" {
		return []string{path}
	}
	if path := getString(data, "filePath"); path != "" {
		return []string{path}
	}
	if raw, ok := data["files"]; ok {
		switch v := raw.(type) {
		case []string:
			return v
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok && s != "" {
					out = append(out, s)
				}
			}
			return out
		}
	}
	return nil
}

func getNumber(m map[string]any, key string) (int, bool) {
	if m == nil {
		return 0, false
	}
	value, ok := m[key]
	if !ok {
		return 0, false
	}
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case int32:
		return int(v), true
	case float64:
		return int(v), true
	case float32:
		return int(v), true
	case string:
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func getBool(m map[string]any, key string) (bool, bool) {
	if m == nil {
		return false, false
	}
	value, ok := m[key]
	if !ok {
		return false, false
	}
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		s := strings.TrimSpace(strings.ToLower(v))
		if s == "true" || s == "1" || s == "yes" {
			return true, true
		}
		if s == "false" || s == "0" || s == "no" {
			return false, true
		}
	}
	return false, false
}

func getFloat(m map[string]any, key string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	value, ok := m[key]
	if !ok {
		return 0, false
	}
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case int32:
		return float64(v), true
	case string:
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func parseRLMScratchpadEntries(raw any) []widgets.RLMScratchpadEntry {
	if raw == nil {
		return nil
	}
	entries := []widgets.RLMScratchpadEntry{}
	switch list := raw.(type) {
	case []widgets.RLMScratchpadEntry:
		return append(entries, list...)
	case []map[string]any:
		for _, item := range list {
			entries = append(entries, widgets.RLMScratchpadEntry{
				Key:     getString(item, "key"),
				Type:    getString(item, "type"),
				Summary: getString(item, "summary"),
			})
		}
	case []any:
		for _, item := range list {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			entries = append(entries, widgets.RLMScratchpadEntry{
				Key:     getString(entry, "key"),
				Type:    getString(entry, "type"),
				Summary: getString(entry, "summary"),
			})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	return entries
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func getInt(m map[string]any, key string) int {
	if v, ok := m[key]; ok {
		switch val := v.(type) {
		case int:
			return val
		case int32:
			return int(val)
		case int64:
			return int(val)
		case float64:
			return int(val)
		}
	}
	return 0
}

func touchSummaryFromEvent(event telemetry.Event) (widgets.TouchSummary, time.Time) {
	data := event.Data
	path := getString(data, "filePath")
	if path == "" {
		path = getString(data, "path")
	}
	if path == "" {
		path = getString(data, "file_path")
	}
	summary := widgets.TouchSummary{
		Path:      path,
		Operation: getString(data, "operationType"),
		Ranges:    extractTouchRanges(data),
	}
	expiresAt := extractTime(data, "expiresAt")
	return summary, expiresAt
}

func extractTouchRanges(data map[string]any) []widgets.TouchRange {
	if data == nil {
		return nil
	}
	switch ranges := data["ranges"].(type) {
	case []touch.LineRange:
		out := make([]widgets.TouchRange, 0, len(ranges))
		for _, r := range ranges {
			out = append(out, widgets.TouchRange{Start: r.Start, End: r.End})
		}
		return out
	case []any:
		out := make([]widgets.TouchRange, 0, len(ranges))
		for _, item := range ranges {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			start := getInt(entry, "start")
			end := getInt(entry, "end")
			if start == 0 && end == 0 {
				continue
			}
			if end == 0 {
				end = start
			}
			out = append(out, widgets.TouchRange{Start: start, End: end})
		}
		return out
	default:
		return nil
	}
}

func extractTime(data map[string]any, key string) time.Time {
	if data == nil {
		return time.Time{}
	}
	switch v := data[key].(type) {
	case time.Time:
		return v
	case string:
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func (b *TelemetryUIBridge) collectTouches() []widgets.TouchSummary {
	now := time.Now()
	touches := make([]touchEntry, 0, len(b.activeTouches))
	for id, entry := range b.activeTouches {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(b.activeTouches, id)
			continue
		}
		touches = append(touches, entry)
	}
	sort.Slice(touches, func(i, j int) bool {
		return touches[i].startedAt.After(touches[j].startedAt)
	})
	if len(touches) > maxTouchEntries {
		touches = touches[:maxTouchEntries]
	}
	out := make([]widgets.TouchSummary, 0, len(touches))
	for _, entry := range touches {
		out = append(out, entry.summary)
	}
	return out
}
