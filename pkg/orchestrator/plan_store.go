package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
	"time"

	"m31labs.dev/buckley/pkg/paths"
)

// PlanStore defines persistence helpers for plans and related logs.
//
//go:generate mockgen -package=orchestrator -destination=mock_plan_store_test.go github.com/odvcencio/buckley/pkg/orchestrator PlanStore
type PlanStore interface {
	SavePlan(plan *Plan) error
	LoadPlan(planID string) (*Plan, error)
	ListPlans() ([]Plan, error)
	ReadLog(planID string, logKind string, limit int) ([]string, string, error)
}

// FilePlanStore persists plans as JSON/Markdown files under docs/plans.
type FilePlanStore struct {
	planDir string
}

// NewFilePlanStore constructs a file-backed plan store rooted at planDir.
func NewFilePlanStore(planDir string) *FilePlanStore {
	if strings.TrimSpace(planDir) == "" {
		planDir = filepath.Join("docs", "plans")
	}
	return &FilePlanStore{planDir: planDir}
}

func (s *FilePlanStore) ensureDir() error {
	return os.MkdirAll(s.planDir, 0o755)
}

func validatePlanID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("plan id required")
	}
	if id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") || filepath.Base(id) != id {
		return fmt.Errorf("invalid plan id %q", id)
	}
	return nil
}

// SavePlan writes both JSON + Markdown plan artifacts.
func (s *FilePlanStore) SavePlan(plan *Plan) error {
	if plan == nil {
		return fmt.Errorf("plan is nil")
	}
	if plan.ID != "" {
		if err := validatePlanID(plan.ID); err != nil {
			return err
		}
	}
	if err := s.ensureDir(); err != nil {
		return fmt.Errorf("failed to create plans directory: %w", err)
	}

	assignPlanLogs(plan)

	jsonPath := filepath.Join(s.planDir, plan.ID+".json")
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal plan: %w", err)
	}

	mdPath := filepath.Join(s.planDir, plan.ID+".md")
	content, err := renderPlanTemplate(plan)
	if err != nil {
		return fmt.Errorf("failed to render plan template: %w", err)
	}

	if err := writeFileAtomically(jsonPath, data, 0o644); err != nil {
		return fmt.Errorf("failed to write JSON plan: %w", err)
	}
	if err := writeFileAtomically(mdPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("failed to write markdown plan: %w", err)
	}

	return nil
}

func writeFileAtomically(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-plan-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := dirFile.Sync()
	closeErr := dirFile.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOSYS) && !errors.Is(syncErr, syscall.EBADF) {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

// LoadPlan reads a plan from the plan directory.
func (s *FilePlanStore) LoadPlan(planID string) (*Plan, error) {
	if err := validatePlanID(planID); err != nil {
		return nil, err
	}
	path := filepath.Join(s.planDir, planID+".json")
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read plan: %w", err)
	}
	var plan Plan
	if err := json.Unmarshal(content, &plan); err != nil {
		return nil, fmt.Errorf("failed to parse plan: %w", err)
	}
	return &plan, nil
}

// ListPlans returns every saved plan under the plan directory.
func (s *FilePlanStore) ListPlans() ([]Plan, error) {
	entries, err := os.ReadDir(s.planDir)
	if errors.Is(err, os.ErrNotExist) {
		return []Plan{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read plans directory: %w", err)
	}
	var plans []Plan
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		planID := strings.TrimSuffix(entry.Name(), ".json")
		plan, err := s.LoadPlan(planID)
		if err != nil {
			continue
		}
		plans = append(plans, *plan)
	}
	return plans, nil
}

// ReadLog returns log entries for builder/review/research.
func (s *FilePlanStore) ReadLog(planID string, logKind string, limit int) ([]string, string, error) {
	plan, err := s.LoadPlan(planID)
	if err != nil {
		return nil, "", err
	}
	logPath, err := resolvePlanLogPath(plan, logKind)
	if err != nil {
		return nil, "", err
	}
	entries, err := readLogTail(logPath, limit)
	if err != nil {
		return nil, "", err
	}
	return entries, logPath, nil
}

func assignPlanLogs(plan *Plan) {
	if plan == nil {
		return
	}
	logDir := logsDirectoryForPlan(plan)
	now := time.Now()
	plan.Logs = PlanLogs{
		BaseDir:     logDir,
		BuilderLog:  filepath.Join(logDir, "builder.jsonl"),
		ReviewLog:   filepath.Join(logDir, "review.jsonl"),
		ResearchLog: filepath.Join(logDir, "research.jsonl"),
		UpdatedAt:   now,
	}
	if plan.Context.ResearchLogPath == "" {
		plan.Context.ResearchLogPath = plan.Logs.ResearchLog
	}
	if plan.Context.ResearchLoggedAt.IsZero() {
		plan.Context.ResearchLoggedAt = now
	}
}

func logsDirectoryForPlan(plan *Plan) string {
	identifier := SanitizeIdentifier(plan.ID)
	if identifier == "" {
		identifier = SanitizeIdentifier(plan.FeatureName)
	}
	if identifier == "" {
		identifier = "default"
	}
	return paths.BuckleyLogsDir(identifier)
}

func renderPlanTemplate(plan *Plan) (string, error) {
	type TemplateData struct {
		*Plan
		CompletedCount int
		RemainingCount int
	}
	completed := 0
	for _, task := range plan.Tasks {
		if task.Status == TaskCompleted {
			completed++
		}
	}
	data := TemplateData{
		Plan:           plan,
		CompletedCount: completed,
		RemainingCount: len(plan.Tasks) - completed,
	}
	tmpl, err := template.New("plan").Parse(planTemplateContent)
	if err != nil {
		return "", fmt.Errorf("failed to parse template: %w", err)
	}
	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("failed to execute template: %w", err)
	}
	return buf.String(), nil
}

func resolvePlanLogPath(plan *Plan, kind string) (string, error) {
	if plan == nil {
		return "", fmt.Errorf("plan not found")
	}
	if plan.Logs.BaseDir == "" {
		plan.Logs.BaseDir = logsDirectoryForPlan(plan)
	}
	switch kind {
	case "builder":
		if plan.Logs.BuilderLog != "" {
			return plan.Logs.BuilderLog, nil
		}
	case "review":
		if plan.Logs.ReviewLog != "" {
			return plan.Logs.ReviewLog, nil
		}
	case "research":
		if plan.Logs.ResearchLog != "" {
			return plan.Logs.ResearchLog, nil
		}
	default:
		return "", fmt.Errorf("unknown log kind: %s", kind)
	}
	return "", fmt.Errorf("log path not recorded for %s", kind)
}

const maxReadLogTailBytes = 4 << 20

func readLogTail(path string, limit int) ([]string, error) {
	if strings.TrimSpace(path) == "" {
		return []string{}, nil
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if limit > 0 {
		info, err := file.Stat()
		if err != nil {
			return nil, err
		}
		// Grow the suffix geometrically for long lines or trailing blank
		// lines. Discard the partial line at the start of each window.
		for width := int64(4096); info.Mode().IsRegular() && width < info.Size(); width *= 2 {
			buf := make([]byte, width)
			n, err := file.ReadAt(buf, info.Size()-width)
			if err != nil && err != io.EOF {
				return nil, err
			}
			_, suffix, _ := strings.Cut(string(buf[:n]), "\n")
			content := strings.TrimSpace(suffix)
			if strings.Count(content, "\n") >= limit {
				lines := strings.Split(content, "\n")
				return lines[len(lines)-limit:], nil
			}
		}
	}
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().IsRegular() && info.Size() > maxReadLogTailBytes {
		if _, err := file.Seek(info.Size()-maxReadLogTailBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, maxReadLogTailBytes))
	if err != nil {
		return nil, err
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return []string{}, nil
	}
	lines := strings.Split(content, "\n")
	if limit > 0 && len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines, nil
}
