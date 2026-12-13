package overlay

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const (
	defaultQualityGateTimeoutSeconds = 120
	maxQualityGateTimeoutSeconds     = 600
	maxQualityGateOutputBytes        = 8192
)

// QualityGate defines a declarative shell verification gate evaluated in the
// workspace or combined overlay session.
type QualityGate struct {
	Name           string `json:"name"`
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Required       bool   `json:"required"`
}

// QualityGateResult captures the outcome and timing of one evaluated gate.
type QualityGateResult struct {
	Name       string `json:"name"`
	Command    string `json:"command"`
	Passed     bool   `json:"passed"`
	Required   bool   `json:"required"`
	DurationMS int64  `json:"duration_ms"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
}

// EvaluateQualityGates executes gates in order inside workDir. When any
// gate with Required=true fails, a combined error describing the failing gates
// is returned alongside all recorded gate results.
func EvaluateQualityGates(ctx context.Context, workDir string, gates []QualityGate) ([]QualityGateResult, error) {
	if len(gates) == 0 {
		return nil, nil
	}
	absRoot, err := canonicalWorkDir(workDir)
	if err != nil {
		return nil, err
	}
	return evaluateQualityGatesWithRunner(ctx, gates, func(cmdStr string) (string, []string, string) {
		return "sh", []string{"-c", cmdStr}, absRoot
	})
}

// EvaluateQualityGatesInSession executes gates inside sess (using
// sess.WrapCommand when sess is non-nil, supporting both bubblewrap and
// snapshot-dir overlays) before falling back to an empty working directory error.
func EvaluateQualityGatesInSession(ctx context.Context, sess *Session, gates []QualityGate) ([]QualityGateResult, error) {
	if len(gates) == 0 {
		return nil, nil
	}
	if sess == nil {
		return nil, fmt.Errorf("overlay: nil session for quality gates")
	}
	return evaluateQualityGatesWithRunner(ctx, gates, func(cmdStr string) (string, []string, string) {
		return sess.WrapCommand("sh", []string{"-c", cmdStr})
	})
}

func evaluateQualityGatesWithRunner(ctx context.Context, gates []QualityGate, wrap func(cmdStr string) (bin string, args []string, dir string)) ([]QualityGateResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	results := make([]QualityGateResult, 0, len(gates))
	var failedRequired []string
	for i, gate := range gates {
		name := strings.TrimSpace(gate.Name)
		if name == "" {
			name = fmt.Sprintf("gate-%d", i+1)
		}
		cmdStr := strings.TrimSpace(gate.Command)
		if cmdStr == "" {
			res := QualityGateResult{
				Name:     name,
				Command:  gate.Command,
				Passed:   false,
				Required: gate.Required,
				Error:    "quality gate command must not be empty",
			}
			results = append(results, res)
			if gate.Required {
				failedRequired = append(failedRequired, name)
			}
			continue
		}

		timeoutSec := gate.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = defaultQualityGateTimeoutSeconds
		} else if timeoutSec > maxQualityGateTimeoutSeconds {
			timeoutSec = maxQualityGateTimeoutSeconds
		}
		runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
		bin, args, dir := wrap(cmdStr)
		start := time.Now()
		cmd := exec.CommandContext(runCtx, bin, args...)
		if dir != "" {
			cmd.Dir = dir
		}
		rawOut, runErr := cmd.CombinedOutput()
		durMS := time.Since(start).Milliseconds()
		cancel()

		outStr := truncateToBytes(strings.TrimSpace(string(rawOut)), maxQualityGateOutputBytes)
		res := QualityGateResult{
			Name:       name,
			Command:    cmdStr,
			Passed:     runErr == nil,
			Required:   gate.Required,
			DurationMS: durMS,
			Output:     outStr,
		}
		if runErr != nil {
			res.Error = runErr.Error()
			if gate.Required {
				failedRequired = append(failedRequired, name)
			}
		}
		results = append(results, res)
	}
	if len(failedRequired) > 0 {
		return results, fmt.Errorf("overlay: required quality gate(s) failed: %s", strings.Join(failedRequired, ", "))
	}
	return results, nil
}
