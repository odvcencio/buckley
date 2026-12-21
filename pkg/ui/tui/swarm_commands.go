package tui

import (
	"context"
	"fmt"
	"strings"

	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const swarmCommandUsage = `Usage: /swarm <command>
  /swarm plan [--model id] [--isolation overlay|cell|vm|none] [--file-slices] <targets...> -- <goal>
  /swarm check <path|@template>
  /swarm run <path|@template> [--param k=v ...]
  /swarm list | inspect <id>
  /swarm status <id> | runs [status] | pause <id> [reason] | resume <id> | stop <id> [reason]
  /swarm profiles`

type parsedSwarmCommand struct {
	action string
	params map[string]any
}

func parseSwarmCommand(args []string) (parsedSwarmCommand, error) {
	usageErr := func() (parsedSwarmCommand, error) { return parsedSwarmCommand{}, fmt.Errorf("%s", swarmCommandUsage) }
	if len(args) == 0 || strings.EqualFold(args[0], "help") {
		return parsedSwarmCommand{action: "help"}, nil
	}
	action := strings.ToLower(args[0])
	params := map[string]any{"action": action}
	switch action {
	case "plan":
		separator := -1
		for i, arg := range args[1:] {
			if arg == "--" { separator = i + 1; break }
		}
		if separator < 0 || separator == len(args)-1 || separator == 1 { return usageErr() }
		var targets []string
		for i := 1; i < separator; i++ {
			switch args[i] {
			case "--model", "--isolation":
				if i+1 >= separator { return usageErr() }
				key, value := strings.TrimPrefix(args[i], "--"), args[i+1]
				if strings.TrimSpace(value) == "" { return usageErr() }
				if key == "isolation" && value != "overlay" && value != "cell" && value != "vm" && value != "none" { return usageErr() }
				params[key] = value
				i++
			case "--file-slices":
				params["file_slices"] = true
			default:
				if strings.HasPrefix(args[i], "-") { return usageErr() }
				targets = append(targets, args[i])
			}
		}
		if len(targets) == 0 || strings.TrimSpace(strings.Join(args[separator+1:], " ")) == "" { return usageErr() }
		params["targets"] = targets
		params["goal"] = strings.Join(args[separator+1:], " ")
	case "check":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" { return usageErr() }
		params["path"] = args[1]
	case "run":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" { return usageErr() }
		params["path"] = args[1]
		values := map[string]any{}
		for i := 2; i < len(args); i++ {
			if args[i] != "--param" || i+1 >= len(args) { return usageErr() }
			key, value, ok := strings.Cut(args[i+1], "=")
			if !ok || strings.TrimSpace(key) == "" { return usageErr() }
			values[key] = value
			i++
		}
		if len(values) > 0 { params["params"] = values }
	case "list":
		if len(args) != 1 { return usageErr() }
	case "inspect":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" { return usageErr() }
		params["run_id"] = args[1]
	case "status", "resume":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" { return usageErr() }
		params["run_id"] = args[1]
	case "runs":
		if len(args) > 2 { return usageErr() }
		if len(args) == 2 { params["status"] = args[1] }
	case "pause", "stop":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" { return usageErr() }
		params["run_id"] = args[1]
		if len(args) > 2 { params["reason"] = strings.Join(args[2:], " ") }
	case "profiles":
		if len(args) != 1 { return usageErr() }
		params["action"] = "list_profiles"
	default:
		return usageErr()
	}
	return parsedSwarmCommand{action: action, params: params}, nil
}

func (c *Controller) handleSwarmCommand(args []string) {
	command, err := parseSwarmCommand(args)
	if err != nil { c.app.AddMessage(err.Error(), "system"); return }
	if command.action == "help" { c.app.AddMessage(swarmCommandUsage, "system"); return }
	if command.action == "list" {
		c.app.AddMessage(formatSwarmListDirect(20), "system")
		return
	}
	if command.action == "inspect" {
		c.app.AddMessage(formatSwarmInspectDirect(fmt.Sprint(command.params["run_id"])), "system")
		return
	}
	sess := c.currentSessionState()
	if sess == nil || sess.ToolRegistry == nil { c.app.AddMessage("Swarm controls are unavailable in this session.", "system"); return }
	if command.action == "profiles" {
		if _, ok := sess.ToolRegistry.Get("spawn_subagent"); !ok {
			c.app.AddMessage(formatWorkerProfiles(pkgeusocia.ListWorkerProfiles()), "system")
			return
		}
		command.params["action"] = "list_profiles"
		result, err := sess.ToolRegistry.ExecuteWithContext(builtin.WithUserInitiatedSubagentCommand(context.Background()), "spawn_subagent", command.params)
		if err != nil || result == nil || !result.Success {
			c.app.AddMessage(formatWorkerProfiles(pkgeusocia.ListWorkerProfiles()), "system")
			return
		}
		if message := formatSwarmResult("profiles", result); message != "" { c.app.AddMessage(message, "system") } else { c.app.AddMessage(formatWorkerProfiles(pkgeusocia.ListWorkerProfiles()), "system") }
		return
	}
	if command.action == "run" {
		c.app.AddMessage("Starting swarm "+fmt.Sprint(command.params["path"])+"...", "system")
		go c.runSwarm(sess, command.params)
		return
	}
	if command.action == "plan" {
		if _, ok := sess.ToolRegistry.Get("eusocia"); !ok {
			command.params["action"] = "swarm_plan"
			c.executeSwarmTool(sess, "spawn_subagent", command.action, command.params, true)
			return
		}
	}
	c.executeSwarmTool(sess, "eusocia", command.action, command.params, command.action == "plan")
}

func (c *Controller) executeSwarmTool(sess *SessionState, name, action string, params map[string]any, fallback bool) {
	result, err := sess.ToolRegistry.ExecuteWithContext(c.shutdownContext(), name, params)
	if fallback && (err != nil && isInvalidEusociaAction(err.Error()) || result == nil || !result.Success && isInvalidEusociaAction(result.Error)) {
		params["action"] = "swarm_plan"
		result, err = sess.ToolRegistry.ExecuteWithContext(c.shutdownContext(), "spawn_subagent", params)
	}
	if err != nil { c.app.AddMessage("Swarm command failed: "+err.Error(), "system"); return }
	if result == nil { c.app.AddMessage("Swarm command returned no result.", "system"); return }
	message := formatSwarmResult(action, result)
	if message == "" { message = "Swarm command returned no usable result." }
	c.app.AddMessage(message, "system")
}

func isInvalidEusociaAction(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "unknown action") || strings.Contains(m, "invalid action") || strings.Contains(m, "unsupported action") || strings.Contains(m, "tool not found")
}

func (c *Controller) runSwarm(sess *SessionState, params map[string]any) {
	lifetime := c.shutdownContext()
	post := func(text string) {
		if lifetime.Err() != nil {
			return
		}
		c.app.Post(AddMessageMsg{SessionID: sess.ID, Epoch: c.app.presentationEpoch.Load(), Content: text, Source: "system"})
	}
	if lifetime.Err() != nil {
		return
	}
	result, err := sess.ToolRegistry.ExecuteWithContext(lifetime, "eusocia", params)
	if lifetime.Err() != nil {
		return
	}
	if err != nil {
		post("Swarm failed: " + err.Error())
		return
	}
	if result == nil {
		post("Swarm returned no result.")
		return
	}
	post(formatSwarmResult("run", result))
}

func formatSwarmResult(action string, result *builtin.Result) string {
	if result == nil { return "" }
	if !result.Success {
		if result.Error != "" { return "Swarm " + action + " failed: " + result.Error }
		return "Swarm " + action + " failed."
	}
	data := result.Data
	if action == "plan" {
		var out strings.Builder
		fmt.Fprintf(&out, "Swarm plan created for %v target(s).", data["targets"])
		for _, key := range []string{"summary", "preview", "eus", "content"} {
			if value, ok := data[key].(string); ok && strings.TrimSpace(value) != "" { fmt.Fprintf(&out, "\n\n%s", value); if key == "preview" || key == "eus" || key == "content" { break } }
		}
		return out.String()
	}
	if action == "run" {
		var out strings.Builder
		fmt.Fprintf(&out, "Swarm run %v: %v", data["run_id"], data["status"])
		if files, ok := data["promoted_files"]; ok { fmt.Fprintf(&out, "\nPromoted files: %v", files) }
		if cost, ok := data["total_cost_usd"]; ok { fmt.Fprintf(&out, "\nTotal cost: $%v", cost) } else if cost, ok := data["cost_usd"]; ok { fmt.Fprintf(&out, "\nTotal cost: $%v", cost) }
		return out.String()
	}
	if action == "profiles" {
		if profiles, ok := data["profiles"]; ok { return fmt.Sprintf("Swarm profiles:\n%v", profiles) }
	}
	for _, key := range []string{"message", "summary", "output"} {
		if value, ok := data[key].(string); ok && strings.TrimSpace(value) != "" { return value }
	}
	if len(data) == 0 { return "Swarm " + action + " completed." }
	return fmt.Sprintf("Swarm %s: %v", action, data)
}

func formatWorkerProfiles(profiles []pkgeusocia.WorkerProfile) string {
	if len(profiles) == 0 { return "No swarm worker profiles available." }
	var out strings.Builder
	out.WriteString("Swarm worker profiles:")
	for _, profile := range profiles { fmt.Fprintf(&out, "\n- %s: %s", profile.Name, profile.Description) }
	return out.String()
}

