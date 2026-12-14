# Buckley documentation

This directory holds **operator documentation** — what you need to install,
configure, run, and troubleshoot Buckley.

| Guide | Covers |
|---|---|
| [Introduction](index.md) | What Buckley is |
| [CLI Reference](CLI.md) | Commands and flags |
| [Context and token budgets](context-economy.md) | Select evidence, run a small worker and measure cost per answer |
| [Configuration](CONFIGURATION.md) | `config.yaml`, environment, models |
| [Running Goals](goals.md) | Durable long-horizon work, budgets, reports |
| [Durable Execution](durable-execution.md) | `runledger`, evidence, `goal worker` |
| [Agent Architecture](agent-architecture.md) | Canonical Hyphae index and ADRs |
| [Decisions](DECISIONS.md) | Architecture decision records |
| [Code Mode](code-mode.md) | The sandboxed code-execution surface |
| [Troubleshooting](troubleshooting.md) | Symptoms and fixes |
| [Mission Control](MISSION_CONTROL.md) | GoSX browser interface |
| [Editor Integration](ACP.md) | ACP clients (Zed, JetBrains, Neovim) |

## Architecture, concepts, and decisions

Internal knowledge — architecture overviews, concept references, ADRs,
and analyses — is canonical in the Hyphae space `hypha://m31labs/buckley`,
not in this repository. It is versioned, searchable, and shared across
the whole stack:

```bash
hypha recall "context compaction"
hypha show concept.architecture-overview
hypha show decision.adr-0013-code-execution-surface
```

Keeping one copy avoids the drift that comes from maintaining two.

## Preview the GoSX site

From the repository root, run the following command with Go available:

```bash
./docs/site/build.sh
```

It writes the static site to `dist/docs`. Serve that directory locally with Python:

```bash
python3 -m http.server 8000 --bind 127.0.0.1 --directory dist/docs
```

Open [the local site](http://127.0.0.1:8000/). Press `/` or Ctrl/Cmd+K to use browser-local static search. Queries stay in your browser. Page URLs support `.html` names and clean aliases.

The [context lab](./context-lab.html) compares three recorded source excerpts. Its switches run in the browser without a model call.

Build the site again after editing Markdown, GoSX, or CSS. Add new guides to the page list in `docs/site/main.go`. GitHub Pages publishes the built GoSX site from `dist/docs`.

The site uses Buckley's pinned GoSX compiler and Markdown++ to render static HTML. Keep existing heading links working when adding pages, and rebuild before publishing so the deployed site matches the repository.
