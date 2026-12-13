package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/oklog/ulid/v2"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
	"m31labs.dev/buckley/pkg/toolargs"
)

const maxSwarmRequestSize = 1 << 20

// parseSwarmParams validates the envelope only; the swarm core validates workers.
func parseSwarmParams(data []byte) (map[string]any, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("swarm request is empty")
	}
	if len(data) > maxSwarmRequestSize {
		return nil, fmt.Errorf("swarm request exceeds %d bytes", maxSwarmRequestSize)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("swarm request must be a single JSON object")
	}
	normalized, err := toolargs.NormalizeObject(string(data))
	if err != nil {
		return nil, fmt.Errorf("parse swarm request: %w", err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(normalized, &envelope); err != nil {
		return nil, fmt.Errorf("parse swarm request: %w", err)
	}
	for k := range envelope {
		switch k {
		case "action", "workers", "timeout_seconds", "max_concurrency", "economy", "model", "effort", "verification_command", "overlay", "hydrate", "isolation", "verification_wrapper":
		default:
			return nil, fmt.Errorf("swarm request: unknown field %q", k)
		}
	}
	if v, present := envelope["action"]; present {
		action, ok := v.(string)
		if !ok || action != "swarm" {
			return nil, fmt.Errorf("swarm request action must be \"swarm\"")
		}
	}
	rawWorkersVal, present := envelope["workers"]
	if !present || rawWorkersVal == nil {
		return nil, fmt.Errorf("swarm request requires workers")
	}
	rawWorkers, ok := rawWorkersVal.([]any)
	if !ok {
		return nil, fmt.Errorf("parse swarm request workers: workers must be an array")
	}
	for i, w := range rawWorkers {
		if _, ok := w.(map[string]any); !ok {
			return nil, fmt.Errorf("parse swarm request workers: workers[%d] must be an object", i)
		}
	}
	params := map[string]any{
		"action":  "swarm",
		"workers": rawWorkers,
	}
	if v, present := envelope["timeout_seconds"]; present {
		timeout, ok := v.(float64)
		if !ok {
			return nil, fmt.Errorf("parse swarm request timeout_seconds: timeout_seconds must be a number")
		}
		params["timeout_seconds"] = timeout
	}
	if v, present := envelope["max_concurrency"]; present {
		maxConcurrency, ok := v.(float64)
		if !ok {
			return nil, fmt.Errorf("parse swarm request max_concurrency: max_concurrency must be a number")
		}
		params["max_concurrency"] = maxConcurrency
	}
	if v, present := envelope["economy"]; present {
		economy, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("parse swarm request economy: economy must be a boolean")
		}
		params["economy"] = economy
	}
	if v, present := envelope["model"]; present {
		model, ok := v.(string)
		if !ok || strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("parse swarm request model: model must be a nonempty string")
		}
		params["model"] = model
	}
	if v, present := envelope["effort"]; present {
		effort, ok := v.(string)
		if !ok || strings.TrimSpace(effort) == "" {
			return nil, fmt.Errorf("parse swarm request effort: effort must be a nonempty string")
		}
		params["effort"] = effort
	}
	if v, present := envelope["verification_command"]; present {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("parse swarm request verification_command: verification_command must be a nonempty string")
		}
		params["verification_command"] = strings.TrimSpace(s)
	}
	if v, present := envelope["overlay"]; present {
		switch ov := v.(type) {
		case bool:
			params["overlay"] = ov
		case string:
			if !strings.EqualFold(strings.TrimSpace(ov), "auto") {
				return nil, fmt.Errorf("parse swarm request overlay: overlay must be a boolean or \"auto\"")
			}
			params["overlay"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request overlay: overlay must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["hydrate"]; present {
		switch hv := v.(type) {
		case bool:
			params["hydrate"] = hv
		case string:
			if !strings.EqualFold(strings.TrimSpace(hv), "auto") {
				return nil, fmt.Errorf("parse swarm request hydrate: hydrate must be a boolean or \"auto\"")
			}
			params["hydrate"] = "auto"
		default:
			return nil, fmt.Errorf("parse swarm request hydrate: hydrate must be a boolean or \"auto\"")
		}
	}
	if v, present := envelope["isolation"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request isolation: isolation must be one of \"none\", \"shared\", or \"overlay\"")
		}
		trimmed := strings.TrimSpace(s)
		switch trimmed {
		case "none", "shared", "overlay":
			params["isolation"] = trimmed
		default:
			return nil, fmt.Errorf("parse swarm request isolation: isolation must be one of \"none\", \"shared\", or \"overlay\"")
		}
	}
	if v, present := envelope["verification_wrapper"]; present {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("parse swarm request verification_wrapper: verification_wrapper must be a string")
		}
		if err := builtin.ValidateVerificationWrapper(s); err != nil {
			return nil, fmt.Errorf("parse swarm request verification_wrapper: %w", err)
		}
		params["verification_wrapper"] = strings.TrimSpace(s)
	}
	return params, nil
}

func emitSwarmResult(result *builtin.Result, compact bool, execErr error) error {
	if result != nil {
		if compact {
			result.Data = builtin.CompactSwarmData(result.Data, false)
		}
		if encErr := json.NewEncoder(os.Stdout).Encode(result); encErr != nil {
			return fmt.Errorf("encode swarm result: %w", encErr)
		}
	}
	if execErr != nil {
		return fmt.Errorf("run swarm: %w", execErr)
	}
	if result == nil {
		return fmt.Errorf("run swarm: empty result")
	}
	if !result.Success {
		if result.Error != "" {
			return fmt.Errorf("run swarm: %s", result.Error)
		}
		return fmt.Errorf("run swarm failed")
	}
	return nil
}

func runAgentSwarm(args []string) error {
	compact := false
	entities := ""
	entitiesSet := false
	var tailnetPeers []string
	tailnetWrite := false
	tailnetBalance := false
	tailnetReceipts := false
	recordSwarm := ""
	recordSet := false
	recoverSwarm := ""
	recoverSet := false
	overlaySet := false
	noOverlaySet := false
	hydrateTrue := false
	hydrateFalse := false
	isolation := ""
	isolationSet := false
	verificationWrapper := ""
	verificationWrapperSet := false

	receiveHead := ""
	receiveSet := false
	fileSet := false
	file := "-"
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--file":
			if i+1 >= len(args) {
				return fmt.Errorf("usage: buckley agent swarm --file PATH")
			}
			fileSet = true
			i++
			file = args[i]
		case strings.HasPrefix(args[i], "--file="):
			fileSet = true
			file = strings.TrimPrefix(args[i], "--file=")
		case args[i] == "--entities":
			if entitiesSet {
				return fmt.Errorf("duplicate --entities flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --entities PATH")
			}
			entitiesSet = true
			i++
			entities = args[i]
		case strings.HasPrefix(args[i], "--entities="):
			if entitiesSet {
				return fmt.Errorf("duplicate --entities flag")
			}
			entitiesSet = true
			entities = strings.TrimPrefix(args[i], "--entities=")
			if entities == "" {
				return fmt.Errorf("usage: buckley agent swarm --entities PATH")
			}
		case args[i] == "--tailnet":
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --tailnet [user@]node:/absolute/checkout")
			}
			i++
			tailnetPeers = append(tailnetPeers, args[i])
		case strings.HasPrefix(args[i], "--tailnet="):
			v := strings.TrimPrefix(args[i], "--tailnet=")
			if v == "" {
				return fmt.Errorf("usage: buckley agent swarm --tailnet [user@]node:/absolute/checkout")
			}
			tailnetPeers = append(tailnetPeers, v)
		case args[i] == "--tailnet-write":
			if tailnetWrite {
				return fmt.Errorf("duplicate --tailnet-write flag")
			}
			tailnetWrite = true
		case args[i] == "--tailnet-balance":
			if tailnetBalance {
				return fmt.Errorf("duplicate --tailnet-balance flag")
			}
			tailnetBalance = true
		case args[i] == "--tailnet-receipts":
			if tailnetReceipts {
				return fmt.Errorf("duplicate --tailnet-receipts flag")
			}
			tailnetReceipts = true
		case strings.HasPrefix(args[i], "--record-swarm="):
			if recordSet {
				return fmt.Errorf("duplicate --record-swarm flag")
			}
			recordSet = true
			recordSwarm = strings.TrimPrefix(args[i], "--record-swarm=")
			if recordSwarm == "" {
				return fmt.Errorf("usage: buckley agent swarm --record-swarm=ID")
			}
		case strings.HasPrefix(args[i], "--recover-swarm="):
			if recoverSet {
				return fmt.Errorf("duplicate --recover-swarm flag")
			}
			recoverSet = true
			recoverSwarm = strings.TrimPrefix(args[i], "--recover-swarm=")
			if recoverSwarm == "" {
				return fmt.Errorf("usage: buckley agent swarm --recover-swarm=ID")
			}
		case strings.HasPrefix(args[i], "--receive-writes="):
			if receiveSet {
				return fmt.Errorf("duplicate --receive-writes flag")
			}
			receiveSet = true
			receiveHead = strings.TrimPrefix(args[i], "--receive-writes=")
		case args[i] == "--overlay":
			overlaySet = true
		case args[i] == "--no-overlay":
			noOverlaySet = true
		case args[i] == "--hydrate":
			hydrateTrue = true
		case args[i] == "--no-hydrate":
			hydrateFalse = true
		case args[i] == "--isolation":
			if isolationSet {
				return fmt.Errorf("duplicate --isolation flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --isolation MODE")
			}
			isolationSet = true
			i++
			isolation = strings.TrimSpace(args[i])
			if isolation != "none" && isolation != "shared" && isolation != "overlay" {
				return fmt.Errorf("invalid --isolation %q: must be none, shared, or overlay", args[i])
			}
		case strings.HasPrefix(args[i], "--isolation="):
			if isolationSet {
				return fmt.Errorf("duplicate --isolation flag")
			}
			isolationSet = true
			isolation = strings.TrimSpace(strings.TrimPrefix(args[i], "--isolation="))
			if isolation != "none" && isolation != "shared" && isolation != "overlay" {
				return fmt.Errorf("invalid --isolation %q: must be none, shared, or overlay", isolation)
			}
		case args[i] == "--verification-wrapper":
			if verificationWrapperSet {
				return fmt.Errorf("duplicate --verification-wrapper flag")
			}
			if i+1 >= len(args) || args[i+1] == "" {
				return fmt.Errorf("usage: buckley agent swarm --verification-wrapper WRAPPER")
			}
			verificationWrapperSet = true
			i++
			verificationWrapper = args[i]
			if err := builtin.ValidateVerificationWrapper(verificationWrapper); err != nil {
				return fmt.Errorf("invalid --verification-wrapper %q: %w", verificationWrapper, err)
			}
		case strings.HasPrefix(args[i], "--verification-wrapper="):
			if verificationWrapperSet {
				return fmt.Errorf("duplicate --verification-wrapper flag")
			}
			verificationWrapperSet = true
			verificationWrapper = strings.TrimPrefix(args[i], "--verification-wrapper=")
			if err := builtin.ValidateVerificationWrapper(verificationWrapper); err != nil {
				return fmt.Errorf("invalid --verification-wrapper %q: %w", verificationWrapper, err)
			}
		case args[i] == "--compact":
			compact = true
		case args[i] == "-h" || args[i] == "--help":
			fmt.Println("usage: buckley agent swarm [--compact] --file PATH")
			fmt.Println("usage: buckley agent swarm --entities PATH")
			fmt.Println("Example: buckley agent swarm --entities pkg/example/example.go")
			fmt.Println("Reads one JSON swarm request from PATH, or stdin when PATH is - or omitted.")
			fmt.Println("Edits lock the changed declarations automatically. Other changes lock the file.")
			fmt.Println("Set resources to reserve targets at launch. Grant graft_coord for messaging and run_verification for checks. Set top-level verification_command for a shared verification command.")
			fmt.Println("Inspect running workers and locks with buckley agent coord status --json.")
			fmt.Println("--tailnet [user@]node:/absolute/checkout may be repeated to run workers on tailnet peers.")
			fmt.Println("Local and peer checkouts must be trusted, with matching HEAD and no tracked changes.")
			fmt.Println("By default tailnet workers must use allowed_tools [] or only read_file / run_verification and read-only discovery tools search_text, find_files, list_directory, code_outline, find_symbol.")
			fmt.Println("--tailnet cannot be combined with --entities.")
			fmt.Println("--tailnet-write allows edit_file on declared, tracked resources. Review data.patches before applying.")
			fmt.Println("--receive-writes=HEAD is an internal receiver flag and cannot be combined with --tailnet, --tailnet-write, or --entities.")
			fmt.Println("--tailnet-balance requires --tailnet and balances work across peers.")
			fmt.Println("--tailnet-receipts requires --tailnet and streams worker receipts.")
			fmt.Println("--record-swarm=ID is an internal flag requiring stdin, no --tailnet peers, and no --compact.")
			fmt.Println("--recover-swarm=ID is a standalone internal flag; it does not execute a swarm.")
			fmt.Println("--overlay enables an overlay workspace for swarm workers.")
			fmt.Println("--no-overlay disables the overlay workspace for swarm workers.")
			fmt.Println("--hydrate enables hydration for swarm workers, or set hydrate to true, false, or \"auto\" in the swarm request.")
			fmt.Println("--no-hydrate disables hydration for swarm workers.")
			fmt.Println("Workers may set id and depends_on to declare dependencies on other workers.")
			fmt.Println("--isolation MODE selects worker isolation: none, shared, or overlay. Use --isolation=MODE or --isolation MODE.")
			fmt.Println("--verification-wrapper WRAPPER selects the verification wrapper (for example local-heavy). Use --verification-wrapper=WRAPPER or --verification-wrapper WRAPPER.")
			fmt.Println("--overlay, --no-overlay, --isolation, and --verification-wrapper cannot be combined with --recover-swarm or --entities, and --overlay cannot be combined with --no-overlay.")
			fmt.Println("--hydrate and --no-hydrate cannot be combined with --recover-swarm or --entities, and --hydrate cannot be combined with --no-hydrate.")
			return nil
		default:
			return fmt.Errorf("usage: buckley agent swarm --file PATH")
		}
	}
	if overlaySet && noOverlaySet {
		return fmt.Errorf("--overlay and --no-overlay cannot be combined")
	}
	if hydrateTrue && hydrateFalse {
		return fmt.Errorf("--hydrate and --no-hydrate cannot be combined")
	}
	if (hydrateTrue || hydrateFalse) && entitiesSet {
		return fmt.Errorf("--hydrate and --no-hydrate cannot be combined with --entities")
	}
	if (overlaySet || noOverlaySet || isolationSet || verificationWrapperSet) && entitiesSet {
		return fmt.Errorf("--overlay, --no-overlay, --isolation, and --verification-wrapper cannot be combined with --entities")
	}
	if recoverSet {
		if compact || entitiesSet || overlaySet || noOverlaySet || isolationSet || verificationWrapperSet || hydrateTrue || hydrateFalse || len(tailnetPeers) > 0 || tailnetWrite || tailnetBalance || tailnetReceipts || receiveSet || fileSet || recordSet {
			return fmt.Errorf("--recover-swarm cannot be combined with other swarm execution flags")
		}
		return recoverSwarmJournal(recoverSwarm)
	}
	if tailnetWrite && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-write requires --tailnet")
	}
	if tailnetBalance && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-balance requires --tailnet")
	}
	if tailnetReceipts && len(tailnetPeers) == 0 {
		return fmt.Errorf("--tailnet-receipts requires --tailnet")
	}
	if recordSet {
		if len(tailnetPeers) > 0 || tailnetWrite || tailnetBalance || tailnetReceipts {
			return fmt.Errorf("--record-swarm cannot be combined with --tailnet flags")
		}
		if entitiesSet {
			return fmt.Errorf("--record-swarm cannot be combined with --entities")
		}
		if compact {
			return fmt.Errorf("--record-swarm cannot be combined with --compact")
		}
		if file != "-" {
			return fmt.Errorf("--record-swarm requires stdin (--file -)")
		}
	}
	if receiveSet {
		if !validTailnetHead(receiveHead) {
			return fmt.Errorf("invalid head %q: expected 40 or 64 lowercase hex characters", receiveHead)
		}
		if len(tailnetPeers) > 0 || tailnetWrite || entitiesSet {
			return fmt.Errorf("--receive-writes cannot be combined with --tailnet, --tailnet-write, or --entities")
		}
		if file != "-" {
			return fmt.Errorf("--receive-writes requires --file -")
		}
	}
	if entitiesSet {
		if len(tailnetPeers) > 0 {
			return fmt.Errorf("--tailnet cannot be combined with --entities")
		}
		if compact || fileSet {
			return fmt.Errorf("--entities cannot be combined with --compact or --file")
		}
		resources, err := graft.EntityResources(".", entities)
		if err != nil {
			return err
		}
		if resources == nil {
			resources = []string{}
		}
		return json.NewEncoder(os.Stdout).Encode(resources)
	}
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(io.LimitReader(os.Stdin, maxSwarmRequestSize+1))
	} else {
		var f *os.File
		f, err = os.Open(file)
		if err == nil {
			defer f.Close()
			data, err = io.ReadAll(io.LimitReader(f, maxSwarmRequestSize+1))
		}
	}
	if err != nil {
		return fmt.Errorf("read swarm request: %w", err)
	}
	params, err := parseSwarmParams(data)
	if err != nil {
		return err
	}
	if hydrateTrue {
		params["hydrate"] = true
	} else if hydrateFalse {
		params["hydrate"] = false
	}
	if overlaySet {
		params["overlay"] = true
	}
	if noOverlaySet {
		params["overlay"] = false
	}
	if isolationSet {
		params["isolation"] = isolation
	}
	if verificationWrapperSet {
		params["verification_wrapper"] = verificationWrapper
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if tailnetBalance {
		ctx = builtin.WithSwarmBalancing(ctx)
	}
	var journal *swarmJournal
	var journalErr error
	if recordSet {
		var err error
		journal, err = openSwarmJournal(recordSwarm)
		if err != nil {
			return fmt.Errorf("open swarm journal: %w", err)
		}
		defer journal.Close()
		ctx = builtin.WithSwarmReceipt(ctx, func(data json.RawMessage) {
			if err := journal.emit("worker", data); err != nil && journalErr == nil {
				journalErr = err
			}
		})
	}
	var paths []string
	if receiveSet {
		var err error
		paths, err = preparePeerWrites(ctx, params, receiveHead)
		if err != nil {
			return err
		}

	}
	if len(tailnetPeers) > 0 {
		for _, peer := range tailnetPeers {
			_, _, _, err := parseTailnetPeer(peer)
			if err != nil {
				return err
			}
		}
		status, root, _, err := projectTrustStatusForPath(".")
		if err != nil {
			return err
		}
		if status != projectTrustTrusted {
			return fmt.Errorf("tailnet swarm requires trusted project")
		}
		statusOut, err := readGitOutput(root, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return err
		}
		if strings.TrimSpace(statusOut) != "" {
			return fmt.Errorf("tailnet swarm requires clean tracked working tree")
		}
		headOut, err := readGitOutput(root, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		head := strings.TrimSpace(headOut)
		if head == "" {
			return fmt.Errorf("tailnet swarm requires HEAD")
		}
		sender := tailnetStreamSender(head, tailnetWrite, tailnetReceipts)
		if tailnetWrite {
			result, execErr := builtin.DispatchWritableSwarm(ctx, params, tailnetPeers, sender)
			return emitSwarmResult(result, compact, execErr)
		}
		result, execErr := builtin.DispatchSwarm(ctx, params, tailnetPeers, sender)
		return emitSwarmResult(result, compact, execErr)
	}
	stores, closeStores, err := openGoalStores()
	if err != nil {
		return fmt.Errorf("swarm storage failure: %w", err)
	}
	defer closeStores()
	registry := tool.NewEmptyRegistry()
	defer registry.Close()
	subagentTool := &builtin.SubagentTool{}
	sessionID := ulid.Make().String()
	subagentTool.SetTelemetry(nil, sessionID)
	subagentTool.SetDurability(stores.ledger, stores.evidence)
	registry.Register(subagentTool)
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	registry.SetWorkDir(workDir)
	result, execErr := registry.ExecuteWithContext(ctx, "spawn_subagent", params)

	if receiveSet && result != nil {
		attachPeerPatch(result, receiveHead, paths)
	}
	if recordSet {
		if result == nil {
			if execErr != nil {
				return fmt.Errorf("run swarm: %w", execErr)
			}
			return fmt.Errorf("run swarm: empty result")
		}
		// Worker records have already been flushed. Keep the manifest bounded.
		if result.Data == nil {
			result.Data = make(map[string]any)
		}
		delete(result.Data, "workers")
		result.Data["receipt_count"] = len(params["workers"].([]any))
		finalData, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("marshal swarm result: %w", err)
		}
		if err := journal.emit("final", finalData); err != nil {
			return fmt.Errorf("record swarm final: %w", err)
		}
		if journalErr != nil {
			return fmt.Errorf("record swarm receipt: %w", journalErr)
		}
		return execErr
	}
	return emitSwarmResult(result, compact, execErr)
}
