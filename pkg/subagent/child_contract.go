package subagent

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"m31labs.dev/buckley/pkg/agentcoord"
)

// ChildContractEnv carries the resolved, versioned execution contract from a
// local-process parent into its Buckley child. It is intentionally an
// environment value rather than a second command-line grammar: it can carry
// prompts and explicit-empty tool allowlists without shell quoting ambiguity.
const ChildContractEnv = "BUCKLEY_SUBAGENT_CONTRACT_V1"

const (
	childContractVersion            = "buckley.subagent-contract/v1"
	childContractSourceScopeVersion = "buckley.subagent-contract/v2"
	maxChildContractBytes           = 64 * 1024
)

// ChildContractGraftVersion is used for graft-mode children. Older children
// reject it, so a graft contract cannot silently run without graft support.
const ChildContractGraftVersion = "buckley.subagent-contract/v3"

// ChildContractAutoVersion is used for automatic graft registration: the
// child registers graft resources dynamically, so no explicit graft_coord
// tool grant is required and normal source scope and tools are preserved.
const ChildContractAutoVersion = "buckley.subagent-contract/v4"

// ChildContract is the subset of a resolved Request that a Buckley child
// needs before it builds its own model and tool runtime. ToolsConstrained
// preserves the important nil-versus-empty distinction: an empty allowlist
// means no tools, while an unconstrained task inherits the child profile.
type ChildContract struct {
	SchemaVersion       string                  `json:"schema_version"`
	RunID               string                  `json:"run_id,omitempty"`
	ParentRunID         string                  `json:"parent_run_id,omitempty"`
	ParentSessionID     string                  `json:"parent_session_id,omitempty"`
	TaskID              string                  `json:"task_id,omitempty"`
	Model               string                  `json:"model,omitempty"`
	Tier                string                  `json:"tier,omitempty"`
	Effort              string                  `json:"effort,omitempty"`
	SystemPrompt        string                  `json:"system_prompt,omitempty"`
	AllowedTools        []string                `json:"allowed_tools,omitempty"`
	SourceScope         *agentcoord.SourceScope `json:"source_scope,omitempty"`
	ToolsConstrained    bool                    `json:"tools_constrained,omitempty"`
	StepCap             int                     `json:"step_cap,omitempty"`
	TimeoutSeconds      int                     `json:"timeout_seconds,omitempty"`
	Budget              agentcoord.Budget       `json:"budget,omitempty"`
	ApprovalPosture     string                  `json:"approval_posture,omitempty"`
	OutputSchema        string                  `json:"output_schema,omitempty"`
	VerificationCommand string                  `json:"verification_command,omitempty"`
	GraftAgentID        string                  `json:"graft_agent_id,omitempty"`
	GraftResources      []string                `json:"graft_resources,omitempty"`
}

// ChildContractFromRequest selects the resolved fields that must survive the
// process boundary. Request.Task is deliberately excluded because it is
// already passed as the child command's task argument.
func ChildContractFromRequest(request Request) ChildContract {
	version := childContractVersion
	if request.SourceScope != nil {
		version = childContractSourceScopeVersion
	}
	return ChildContract{
		SchemaVersion:       version,
		RunID:               strings.TrimSpace(request.ID),
		ParentRunID:         strings.TrimSpace(request.ParentRunID),
		ParentSessionID:     strings.TrimSpace(request.ParentSessionID),
		TaskID:              strings.TrimSpace(request.TaskID),
		Model:               strings.TrimSpace(request.Model),
		Tier:                strings.TrimSpace(string(request.Tier)),
		Effort:              strings.TrimSpace(request.Effort),
		SystemPrompt:        strings.TrimSpace(request.SystemPrompt),
		AllowedTools:        copyStrings(request.AllowedTools),
		SourceScope:         agentcoord.CloneSourceScope(request.SourceScope),
		ToolsConstrained:    request.AllowedTools != nil,
		StepCap:             request.StepCap,
		TimeoutSeconds:      request.TimeoutSeconds,
		Budget:              request.Budget,
		ApprovalPosture:     strings.TrimSpace(request.ApprovalPosture),
		OutputSchema:        strings.TrimSpace(request.OutputSchema),
		VerificationCommand: strings.TrimSpace(request.VerificationCommand),
	}
}

// EncodeChildContract serializes a child contract for ChildContractEnv.
func EncodeChildContract(contract ChildContract) (string, error) {
	if contract.SchemaVersion == "" {
		contract.SchemaVersion = childContractVersion
		if contract.SourceScope != nil {
			contract.SchemaVersion = childContractSourceScopeVersion
		}
		if strings.TrimSpace(contract.GraftAgentID) != "" {
			contract.SchemaVersion = ChildContractGraftVersion
		}
	}
	if err := validateChildContract(contract); err != nil {
		return "", err
	}
	payload, err := json.Marshal(contract)
	if err != nil {
		return "", fmt.Errorf("marshal subagent child contract: %w", err)
	}
	if len(payload) > maxChildContractBytes {
		return "", fmt.Errorf("subagent child contract exceeds %d bytes", maxChildContractBytes)
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

// DecodeChildContract parses ChildContractEnv's value. present reports
// whether the caller supplied a contract at all; malformed contracts fail
// closed rather than allowing a child to run with looser settings.
func DecodeChildContract(value string) (contract ChildContract, present bool, err error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return ChildContract{}, false, nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return ChildContract{}, true, fmt.Errorf("decode subagent child contract: %w", err)
	}
	if len(payload) > maxChildContractBytes {
		return ChildContract{}, true, fmt.Errorf("subagent child contract exceeds %d bytes", maxChildContractBytes)
	}
	if err := json.Unmarshal(payload, &contract); err != nil {
		return ChildContract{}, true, fmt.Errorf("unmarshal subagent child contract: %w", err)
	}
	if contract.SchemaVersion == childContractVersion {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			return ChildContract{}, true, fmt.Errorf("unmarshal subagent child contract: %w", err)
		}
		if _, present := fields["source_scope"]; present {
			return ChildContract{}, true, fmt.Errorf("source_scope requires subagent child contract v2")
		}
	}
	if err := validateChildContract(contract); err != nil {
		return ChildContract{}, true, err
	}
	contract.AllowedTools = copyStrings(contract.AllowedTools)
	contract.GraftResources = copyStrings(contract.GraftResources)
	contract.SourceScope = agentcoord.CloneSourceScope(contract.SourceScope)
	if contract.ToolsConstrained && contract.AllowedTools == nil {
		contract.AllowedTools = []string{}
	}
	return contract, true, nil
}

func validateChildContract(contract ChildContract) error {
	graftAgentID := strings.TrimSpace(contract.GraftAgentID)
	for _, r := range contract.GraftResources {
		if strings.TrimSpace(r) == "" {
			return fmt.Errorf("subagent child contract graft_resources must not contain empty entries")
		}
	}
	hasGraftCoord := false
	for _, t := range contract.AllowedTools {
		if strings.TrimSpace(t) == "graft_coord" {
			hasGraftCoord = true
		}
	}
	if graftAgentID == "" && (len(contract.GraftResources) > 0 || hasGraftCoord) {
		return fmt.Errorf("subagent child contract graft_resources and graft_coord require graft_agent_id")
	}
	switch contract.SchemaVersion {
	case childContractVersion:
		if contract.SourceScope != nil {
			return fmt.Errorf("source_scope requires subagent child contract v2")
		}
		if graftAgentID != "" || len(contract.GraftResources) > 0 {
			return fmt.Errorf("graft requires subagent child contract v3")
		}
	case childContractSourceScopeVersion:
		if contract.SourceScope == nil {
			return fmt.Errorf("subagent child contract v2 requires source_scope")
		}
		if graftAgentID != "" || len(contract.GraftResources) > 0 {
			return fmt.Errorf("graft requires subagent child contract v3")
		}
	case ChildContractGraftVersion:
		if graftAgentID == "" {
			return fmt.Errorf("subagent child contract v3 requires graft_agent_id")
		}
		if contract.SourceScope != nil {
			return fmt.Errorf("subagent child contract v3 must not set source_scope")
		}
		if strings.TrimSpace(contract.RunID) == "" {
			return fmt.Errorf("subagent child contract v3 requires run_id")
		}
		if strings.TrimSpace(contract.ParentSessionID) == "" {
			return fmt.Errorf("subagent child contract v3 requires parent_session_id")
		}
		if !contract.ToolsConstrained {
			return fmt.Errorf("subagent child contract v3 requires tools_constrained")
		}
		if !hasGraftCoord {
			return fmt.Errorf("subagent child contract v3 requires explicit graft_coord tool")
		}
		for _, t := range contract.AllowedTools {
			switch strings.TrimSpace(t) {
			case "graft_coord", "read_file", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "run_verification", "edit_file":
			default:
				return fmt.Errorf("subagent child contract v3 allows only graft_coord, read_file, search_text, find_files, list_directory, code_outline, find_symbol, edit_file, and run_verification tools, got %q", t)
			}
		}
	case ChildContractAutoVersion:
		if graftAgentID == "" {
			return fmt.Errorf("subagent child contract v4 requires graft_agent_id")
		}
		if strings.TrimSpace(contract.RunID) == "" {
			return fmt.Errorf("subagent child contract v4 requires run_id")
		}
		if strings.TrimSpace(contract.ParentSessionID) == "" {
			return fmt.Errorf("subagent child contract v4 requires parent_session_id")
		}
		if hasGraftCoord {
			return fmt.Errorf("subagent child contract v4 must not use explicit graft_coord tool; use v3 for explicit graft_coord")
		}
	default:
		return fmt.Errorf("unsupported subagent child contract version %q", contract.SchemaVersion)
	}
	if err := agentcoord.ValidateSourceScope(contract.SourceScope); err != nil {
		return fmt.Errorf("subagent child contract source_scope: %w", err)
	}
	if contract.StepCap < 0 {
		return fmt.Errorf("subagent child contract step_cap must not be negative")
	}
	if math.IsNaN(contract.Budget.MaxCostUSD) || math.IsInf(contract.Budget.MaxCostUSD, 0) {
		return fmt.Errorf("subagent child contract max_cost_usd must be finite")
	}
	if contract.TimeoutSeconds < 0 || contract.Budget.MaxToolCalls < 0 || contract.Budget.MaxModelRequests < 0 || contract.Budget.MaxElapsedSecond < 0 || contract.Budget.MaxCostUSD < 0 {
		return fmt.Errorf("subagent child contract limits must not be negative")
	}
	if len(strings.TrimSpace(contract.OutputSchema)) > 256 {
		return fmt.Errorf("subagent child contract output_schema exceeds 256 bytes")
	}
	if len(strings.TrimSpace(contract.VerificationCommand)) > 1024 {
		return fmt.Errorf("subagent child contract verification_command exceeds 1024 bytes")
	}
	return nil
}
