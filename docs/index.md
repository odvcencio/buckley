# Buckley

Buckley runs coding agents in the terminal, browser and editor. Resume a saved session, choose a model for each task and control which tools can change your repository.

[Explore the context lab](./context-lab.html) to compare three ways to fit source code into a small prompt, or look up a command in the [CLI reference](./CLI.md).

## Quick Start

```bash
go install m31labs.dev/buckley/cmd/buckley@v0.16.2
export OPENROUTER_API_KEY="your-key"
buckley
```

## Core Concepts

Use the [context and token budget guide](./context-economy.md) to pack source for small models, run swarms and compare answers.

Swarms are thin in-process goroutine swarms with per-command `bwrap` isolation, so each agent command runs confined by bubblewrap rather than sharing a host process. Canopy `::decl:` entity-level locking/editing scopes concurrent edits to individual declarations. Embedded CorkScrewDB repo memory (`buckley recall`) persists repository knowledge that later runs can recall.

### Five Ways to Use It

| Mode | Command | Use Case |
|------|---------|----------|
| **TUI** | `buckley` | Interactive terminal with streaming and approvals |
| **One-shot** | `buckley -p "inspect this repo"` | Scriptable task execution |
| **GoSX** | `buckley serve --browser` | Local Mission Control with live agent telemetry |
| **ACP** | `buckley acp` | ACP-compatible editor agent over stdio |
| **LSP** | `buckley lsp` | Coordinator-backed LSP editor bridge |

### The Workflow

1. **Plan** - `/plan "add user auth"` breaks work into tasks
2. **Execute** - `/execute` runs tasks with self-healing retries
3. **Review** - AI reviews changes before you merge

### One-Shot Commands

```bash
buckley commit    # AI-generated commit message from staged changes
buckley pr        # AI-generated PR description
buckley review    # Code review current changes
buckley review-pr 123 # Review a GitHub PR, CI, and unresolved feedback
buckley buckbot repo # Repository-wide advisory review
buckley hunt      # Scan codebase for improvements
buckley dream     # Architectural analysis
```

Worktree and changes reviews include untracked text files by default (`--unstaged=true`), so their content reaches the model: ignored, secret-like, binary, symlinked and instruction files stay out and are listed in the boundary inventory. With the default `worktree` scope the review also covers the committed branch changes against the base; for staged changes only, run `buckley review --scope changes --unstaged=false`. Or repeat `buckley review --scope worktree --include-untracked path/to/new.go` to name the untracked files yourself; inspect each path for secrets first. PR reviews fail closed unless the local checkout is at the captured PR head. Primary, retry, and approval-critic passes reuse the same immutable verification snapshot. Codex receives a self-contained captured-commit workspace, and approval requires trusted JSONL command events proving classifiable build and test runs over the changed source paths. API-backed tools are confined to an independently materialized copy and can execute only deterministic build/test/check plans with source read-only, private temporary output, a scrubbed environment, and network disabled; API approval requires successful same-toolchain build and test calls covering every changed source package. Project-wide review is explicitly advisory and cannot issue an approval verdict. The interactive TUI highlights supported code fences with Tree-sitter; use `Shift+Enter` for a newline and `Alt+C` to copy the latest code block. Conversation projection keeps the largest compacted history that fits the current provider request.

## Configuration

Buckley looks for config in order:
1. `~/.buckley/config.yaml` (user defaults)
2. `./.buckley/config.yaml` (project overrides)
3. Environment variables (highest priority)

Minimal config - just set your API key:

```yaml
# ~/.buckley/config.yaml
providers:
  openrouter:
    api_key: ${OPENROUTER_API_KEY}
```

## Documentation

| Page | What's There |
|------|--------------|
| [CLI Reference](./CLI.md) | Commands, flags, shortcuts |
| [Configuration](./CONFIGURATION.md) | All config options |
| [Running Goals](./goals.md) | Durable long-horizon work |
| [Durable Execution](./durable-execution.md) | `runledger`, evidence, `goal worker` |
| [Agent Architecture](./agent-architecture.md) | Canonical Hyphae index and ADRs |
| [Code Mode](./code-mode.md) | Audited repository analysis |
| [Troubleshooting](./troubleshooting.md) | Symptoms and fixes |
| [Mission Control](./MISSION_CONTROL.md) | Browser interface and telemetry |
| [Editor Integration](./ACP.md) | Zed ACP (optional LSP bridge) |

## Open Source

MIT licensed. [GitHub](https://github.com/odvcencio/buckley).
