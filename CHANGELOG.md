# Changelog

All notable changes to Buckley will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.16.2] - 2026-12-13

### Performance & Improvements
- **Process-Wide Bounded Overlay Parse Cache (`pkg/overlay`)**: Added a thread-safe `FileSummary` cache (`cachedBuildPaths`, max 2,048 entries) keyed by absolute path, file size, and nanosecond mtime (with streaming FNV-64a validation via pooled 32 KB buffers when mtime is under 2s old) so concurrent swarm workers avoid redundant tree-sitter re-parsing, plus `DirEntry.Type().IsRegular()` fast checks across `HydrateContext` and `structural.go`. Measured `BenchmarkSwarmInProc` (`-count=3`) allocation reductions vs `v0.16.1`: `Workers_1` `855–861 KB → 582–594 KB` (`-31.5%`, `-92.4%` vs `v0.16.0`), `Workers_8` `5.22–5.24 MB → 2.89–2.92 MB` (`-44.6%`), `Workers_16` `10.41–10.44 MB → 5.61–5.65 MB` (`-46.1% B/op`, `83.9k` vs `104.7k allocs/op`, `-95.4%` vs `v0.16.0`).
- **Single-Statement Runledger Appends & WAL Pragmas (`pkg/runledger`)**: Applied `synchronous=NORMAL`, `temp_store=MEMORY`, and `cache_size=-16000` pragmas in `New()`, and collapsed the hot new-event insert in `appendOnce` into a single `INSERT ... ON CONFLICT(event_id) DO NOTHING RETURNING sequence` statement with prompt `ctx.Done()` cancellation and full idempotency/immutability fallback checks.
- **Lean Subagent Command Channels (`pkg/subagent`)**: Shrunk `defaultCommandBuffer` from `64` to `4` and skipped channel allocation entirely (`commands == nil`) in `SpawnWithOptions` for non-interactive runners.
- **Debounced Swarm Snapshot Skipping & Event Handle Reuse (`pkg/tool/builtin`)**: Added `maybeSnapshotLocked` with `snapshotDirty` tracking so rapid non-urgent transitions skip `snapshotLocked()` record copies altogether during the 100ms debounce window while `close()` preserves strict `mu -> persistMu` lock ordering and flushes any dirty snapshot; kept `events.jsonl` open across `emitEvent` calls until `close()`.

## [0.16.1] - 2026-12-13

### Performance & Improvements
- **Pure-Go Scope Guard, Cached Tool Schemas, Prompt Caching & Zero-Spool In-Process Capture (`pkg/tool/builtin`)**: Skipped per-worker on-disk `graft.BeginWorker` blob compression/`fsync` cycles for in-process workers (replacing them with in-memory `inProcScopeGuard`), cached normalized OpenAI function definitions (`inProcToolDefCache`), hoisted route resolution, enabled `PromptCache` + shared `PromptCacheKey` across same-role workers, and kept bounded answers (`<=256 KB`) in memory with `SpoolPath == ""`. Measured `BenchmarkSwarmInProc` (`-count=3`) gains vs `v0.16.0`: `Workers_1` `271.6–300.7 ms → 37.6–48.3 ms` (`855 KB` vs `7.75 MB` allocated), `Workers_8` `1.84–2.14 s → 90.1–95.9 ms` (`5.23 MB` vs `60.4 MB`), `Workers_16` `3.88–4.23 s → 145.3–155.0 ms` (`10.4 MB` vs `121.7 MB`).
- **Scoped Model Initialization (`pkg/model`, `cmd/buckley`)**: Added `Manager.InitializeForModels` and `extractSwarmModels` so swarm startup fetches catalogs only for providers referenced by the swarm's models.
- **SQLite WAL Pragmas & Debounced State Snapshots (`pkg/evidence`, `pkg/tool/builtin`)**: Enabled `synchronous=NORMAL`, `temp_store=MEMORY`, and `cache_size=-16000` on evidence/ledger DBs; coalesced rapid non-terminal `state.json` rewrites to `100ms` intervals while flushing paused/terminal snapshots immediately.
- **Overlay `bwrap` Prefix Caching & Seed Path Fix (`pkg/overlay`)**: Cached immutable `WrapCommand` prefix args, used `fs.DirEntry.Type()` before falling back to `Lstat`, and aligned seeded read-only resolution in `ResolveHostPath` with the `"seeds"` directory.

## [0.16.0] - 2026-12-13

### Added & Improved
- **In-Process Goroutine Swarm Workers (`pkg/tool/builtin`, `cmd/buckley`)**: Swarm workers now default to `execution_mode: "auto"` (running inside lightweight goroutines sharing one initialized `*model.Manager` and HTTP/TLS connection pool, with `execution_mode: "process"` or `--execution-mode` available for explicit opt-out and automatic fallback for `run_shell`, `exec_program`, `graft_coord`, custom binaries, or profiles). Measured `BenchmarkSwarmInProc` retained heap overhead drops to **66.7–78.5 KB/worker** (`Workers_1`), **7.8–11.2 KB/worker** (`Workers_8`), and **4.08–5.14 KB/worker** (`Workers_16`) vs ~64 MB RSS per forked child process.
- **Per-Command `bwrap` Verification & Direct Overlay Tool Routing (`pkg/overlay`, `pkg/tool/builtin`)**: Added `Session.ResolveHostPath` / `ReadFile` / `WriteFile` / `HostPathToLive`, `ReadDeclInSession` / `EditDeclInSession` / `DeleteDeclInSession` / `BatchEditDeclsInSession` / `ListFileDeclsInSession`, `workDirAware.SetOverlaySession`, and `ShellCommandTool.SetCommandWrapper`, routing in-process file/declaration edits directly through `overlay.Session` while spawning `bwrap` only around `run_verification` commands.
- **Zero-Hop Embedded Scratch & Narrowed Entity Presets (`pkg/tool/builtin`)**: Wired `DirectStore` / `DirectRepoStore` / `DirectSignalFn` directly into in-process `scratch_put`, `scratch_query`, `repo_recall`, and `request_scope`; auto-narrowed declaration-scoped (`::decl:`) implementer workers to a 6-tool `entity_editor` toolset with byte-identical static cache-aligned system prompts (`swarm_prompt.go`).
- **Subprocess Worker Startup Fast-Path (`cmd/buckley`)**: Child workers running on the subprocess fallback path skip duplicate config reloads, setup dependency checks, SQLite session store initialization, `AGENTS.md` / hyphae walks, and skill directory scans when `activate_skill` is not granted.

### Fixed & Updated
- **CUDA-Free Linux `cgo` Builds & `go install` (`go.mod`)**: Upgraded `m31labs.dev/corkscrewdb` to `v0.7.1`, gating `m31labs.dev/eos/runtime/backends/cuda` behind `//go:build linux && cgo && cuda` so plain Linux `CGO_ENABLED=1` builds, `-race` suites, `check-deadcode.sh`, and `go install` succeed without CUDA SDK headers.
- **Documentation (`README.md`)**: Updated quick-start install target to `v0.15.1` and documented Swarm v4, declaration-level editing (`read_decl` / `edit_decl` / `edit_decls`), and embedded CorkScrewDB scratch + `buckley recall`.

## [0.15.0] - 2026-12-13

### Added
- **Entity-Level Editing & Locked Swarm Planning (`pkg/overlay`, `pkg/tool`)**: Added `DeleteDecl`, atomic `BatchEditDecls`, `ListFileDecls`, `edit_decl` `delete=true`, listing mode on `read_decl`, atomic `edit_decls` tool with Graft `EditGuard` lock/validate rollback, and Canopy `PlanEntitySlices` generating `path::decl:Symbol` locks in topological package waves (`buckley agent swarm --plan` / `plan`).
- **Persistent CorkScrewDB Repo Memory & Shared gRPC Scratch (`pkg/scratch`, `pkg/tool/builtin`, `cmd/buckley`)**: Added `.buckley/repo.csdb` (`RepoMemory`), `repo_recall` tool, `buckley recall` CLI (`--put-gotcha`, `--json`), automatic `[repo-gotchas]` hydration before worker launches, and gRPC scratch sharing (`GRPCServer`, `OpenRemote`, `BUCKLEY_SCRATCH_GRPC_ADDR`).
- **Swarm v4 Orchestration, Quality Gates & Bisect Recovery (`pkg/overlay`, `pkg/tool/builtin`, `cmd/buckley`)**: Added declarative `quality_gates` (`EvaluateQualityGatesInSession`), `CommitWithBisect` (`bisect_on_verify_failure`) binary-search culprit isolation, adaptive cooldown-aware `swarmModelPool`, speculative `race_models`, cross-process `--resume` partial overlay restoration, `allow_self_spawn`, `--plan --execute`, and `buckley agent swarm dashboard`.

### Fixed
- **Module Metadata Drift (`go.mod`)**: Tidied `github.com/fsnotify/fsnotify`, `go.opentelemetry.io/otel`, and `go.opentelemetry.io/otel/trace` indirect markers so `go mod tidy` leaves a clean working tree.

## [0.14.2] - 2026-12-13

### Added
- **Resumable Failed Worker Overlays & Partial Artifacts (`pkg/tool/builtin`)**: Captured partial overlay edits from failed/budget-exhausted workers onto `swarmOverlayBatch` + `swarmRecord.PartialFiles` (persisted under `<controlDir>/partials/`), folding base snapshots cleanly across retries so retried workers resume from prior edits without reconciliation conflicts.
- **Automatic CorkScrewDB Scratchpad Hydration (`pkg/tool/builtin`)**: Queried the swarm's embedded CorkScrewDB scratchpad before launching workers and injected bounded relevant notes (`## Shared Swarm Scratchpad (Relevant Notes)`) directly into `initial_task`.
- **Polyglot `run_verification` Allowlist (`pkg/tool/builtin`)**: Added `pnpm`, `yarn`, `bun`, `vitest`, `deno`, `uv run pytest`, `ruff check`, `mypy`, `just`, and `zig` verification prefixes while preserving existing execution-flag and shell-syntax guards.
- **Env Embedder Overrides, `buckley info` Visibility & `buckley goal` Semantic Search (`pkg/config`, `pkg/runtime`, `cmd/buckley`)**: Added `BUCKLEY_EMBEDDINGS_MODEL`, `BUCKLEY_EMBEDDINGS_MODELS_DIR`, `BUCKLEY_SCRATCH_EMBEDDER`, and `BUCKLEY_SCRATCH_MODELS_DIR`; exposed scratch/embeddings settings in `buckley info --json`; wired `store.DB()` offline semantic search into `buildGoalToolRegistry`.

### Fixed & Removed
- **Concurrent Graft Repository Locking (`pkg/graft`)**: Added per-repo in-process mutex serialization and bounded backoff retries (`acquireRepoLock`) across `BeginWorker`, `LockEdit`, and `LockFiles`.
- **Dead-Code Elimination Across Waves 1–3 (`scripts/deadcode-baseline.txt`)**: Reduced unreachable functions in `./cmd/buckley` from `660` to `485` (`175` removed across `pkg/` packages).

## [0.14.1] - 2026-12-13

### Added & Changed
- **CorkScrewDB `v0.7.0` with Embedded `omni-563k-refined` (`pkg/scratch`)**: Upgraded `m31labs.dev/corkscrewdb` to `v0.7.0` and enabled `WithEosOmniDefaults()` (4-bit TurboQuant, code-aware BM25F, automatic Matryoshka prefix funneling, and 4x exact rerank), with configurable `scratch.embedder` / `scratch.embedder_dim` / `scratch.models_dir` overrides and YAML `scratch.enabled` propagation into worker scratch tools.
- **Offline Local Semantic Code Search (`pkg/embeddings`, `pkg/runtime`)**: Added `LocalProvider` and `NewLocalSearcher` backed by embedded CorkScrewDB providers (`default`, `auto`, `@dim`, `.omni`/`.mll`, catalog aliases) and wired them into `runtime.ConfigureToolRegistry` (shared by headless and TUI registries), with opt-out via `embeddings.enabled: false`, `BUCKLEY_EMBEDDINGS_DISABLED=1`, or `BUCKLEY_EMBEDDINGS=0`.
- **Test Pipe-Buffer Fix (`cmd/buckley`)**: Drained stdout/stderr test pipes concurrently in `captureStdout` and `captureStderr` to avoid 64 KB pipe deadlocks on `buckley info --json`.

## [0.14.0] - 2026-12-13

### Added
- **Embedded CorkScrewDB Shared Scratchpad (`pkg/scratch`)**: Enabled out of the box via `m31labs.dev/corkscrewdb v0.6.0` for hybrid vector/BM25 worker & orchestrator coordination, with clean opt-out via YAML (`scratch.enabled: false`), environment (`BUCKLEY_SCRATCH_DISABLED=1`, `BUCKLEY_SCRATCH=0`), CLI (`--no-scratch`), or manifest (`"scratch": false`).
- **Swarm v3 Scaling & Orchestration (`pkg/tool/builtin`, `pkg/subagent`, `cmd/buckley`)**: Raised swarm caps to `128` workers and `32` concurrent workers (`DefaultMaxConcurrent = 32`), plus `worker_defaults`, `model_pool` round-robin scheduling, `--dry-run`, `auto_context` Canopy declaration packing, `promote_by_initiative`, `max_verify_concurrency` / `--max-verify-concurrency` verification semaphore, and worker role presets (`scout`, `implementer`, `reviewer`, `verifier`, `repairer`).
- **Declaration & Scratch Worker Tools (`pkg/overlay`, `pkg/tool`)**: Added `read_decl`, `edit_decl`, `scratch_put`, `scratch_query`, and `request_scope` tools wired into the built-in tool registry and parent swarm Unix control socket.
- **Swarm v3 Live Steering & Budget Visibility**: Added `diff`, `scratch`, `grant-scope`, and `wait --until` control endpoints and CLI/subagent actions, `DelegationEnvelope` attenuation (`BUCKLEY_DELEGATION_ENVELOPE_V1`), and inline remaining request/cost budget footers for bounded non-journaled tool rounds.

## [0.13.1] - 2026-12-13

### Fixed
- Windows cross-compilation for detached swarm launches via platform-specific `configureDetachedSwarmCmd` (`_unix.go`/`_windows.go`) instead of Unix-only `syscall.SysProcAttr.Setsid`.
- Deadcode CI ratchet by removing 8 unreachable wrappers/test-only helpers from production builds and refreshing `scripts/deadcode-baseline.txt`.
- Mid-spawn steer delivery race in `swarmController` so steers arriving while a worker is spawning are flushed to the live run immediately upon registration.
- CI `Test (race)` Go setup aligned to `go-version-file: go.mod` (with updated CI workflow contract hash).

## [0.13.0] - 2026-12-13

### Added
- Live swarm control plane over private Unix sockets (`swarmController` / `SwarmControlClient`) with 13 operator CLI subcommands (`buckley agent swarm list|status|watch|wait|steer|enrich|redirect|recall|pause|resume|add|abort|plan`), `--detach`, `--resume`, `--progress`, declarative `pause_before`/`pause_after` breakpoints, and matching `spawn_subagent` `swarm_*` actions.
- Self-healing swarm execution: per-worker `max_retries` with `fallback_model` escalation and overlay discard, combined-overlay `auto_repair` on reconciliation conflicts or combined verification failures, and `commit_policy: "completed"` partial promotion.
- Structured upstream worker handoffs (`handoff`), read-only `role: "review"` gate nodes (`VERDICT: APPROVE`/`REJECT`), cross-package Canopy local Go import and reverse-caller hydration, `verification_command: "auto"` test derivation, and Canopy `PlanSwarmDAG` dependency-wave planning.
- Self-committing swarm workers (`auto_commit`, `--auto-commit`, `--commit-push`, `BUCKLEY_SWARM_AUTO_COMMIT=1`) invoking `buckley commit` with each worker's own model and scoped `--paths`.

## [0.12.0] - 2026-12-12

### Added
- Isolated per-worker swarm overlays (`pkg/overlay`) supporting `bwrap_dirs`, `fuse-overlayfs`, and `snapshot_dir` backends, with Canopy structural 3-way reconciliation, signature-change impact detection, and combined-tree verification (`--overlay`, `--no-overlay`, `--isolation`).
- Swarm DAG scheduling (`id`, `depends_on`) with cycle/validation checks, critical-path envelope timeouts, upstream failure skip cascading, and stacked overlay seeding across dependent workers.
- Canopy-powered auto-hydration (`hydrate` envelope/worker option and `--hydrate`/`--no-hydrate` CLI flags) injecting bounded AST outlines, target entity declarations, and upstream sibling symbols into worker prompts.
- First-class verification wrappers (`--verification-wrapper`, `BUCKLEY_VERIFICATION_WRAPPER`, `local-heavy`, `LOCAL_HEAVY_CLASS`), `go -C` support, and polyglot post-edit diagnostics.
- Support for the headless `agy` backend in `buckley buckbot` and review workflows (`--backend agy`).

## [0.11.9] - 2026-12-12

### Added
- Support shared and per-worker `verification_command` declarations in `buckley agent swarm` that auto-run before final synthesis, plus a grace `run_verification` round when unverified edits reach the model request limit.
- Allow single-quoted `-run` filter patterns and Node/TypeScript checks (`node --test`, `tsc --noEmit`, `npx --no-install tsc --noEmit`, `npm run check`, `npm run typecheck`) in `run_verification`.
- Expose read-only discovery tools (`search_text`, `find_files`, `list_directory`, `code_outline`, `find_symbol`) to Graft and tailnet swarm workers.
- Grant guarded read-only listing and search commands (`ls`, `rg`, `grep`, `git grep`, `git ls-files`) with explicit `permissions.deny` protections for headless `agy` read-only runs.

### Changed
- Derive default swarm envelope timeouts from worker timeouts, concurrency, and Go package serialization bounds (`maxSwarmTimeoutSeconds` raised to 3600s).
- Serialize writable swarm workers targeting `.go` files in the same Go package when verification is active to prevent mid-edit package compilation collisions.

## [0.11.8] - 2026-12-12

### Added
- Stream and save worker receipts with `--tailnet-receipts`. Run `buckley agent swarm --recover-swarm=ID` in the trusted peer checkout to retrieve completed work without repeating edits.
- Distribute swarm tasks by estimated size and peer concurrency with `--tailnet-balance`.
- Use `buckley agent context --spans` to extract matching text from lines that exceed the context budget.

### Changed
- Reserve input space for Buckbot's final answer and reduce repeated context across review shards.
- Reduce allocations in tool output previews, conversation projection, vector search and directory listings.
- Show a preview while large TUI sessions load and skip unchanged Mission Control refreshes.
- Shorten edit locks and reduce contention during agent status queries, session shutdown and independent browser sessions.
- Load the documentation search index on demand.

### Fixed
- Show the newest transcript messages in session details and keep scrollback stable during live updates.
- Detect peer edits hidden by Git index flags when collecting patches.

## [0.11.7] - 2026-12-12

### Added
- Add GoSX documentation with local search and URL compatibility.
- Add a context lab for inspecting agent context.
- Use `buckley agent context` to select relevant source lines under a byte limit.
- Add distributed swarm support over a tailnet via `--tailnet`, plus opt-in `--tailnet-write` for scoped tracked edits and peer patches.

### Changed
- Preserve the original request and recent corrections in fallback summaries.
- Prioritize important review evidence under tight prompt budgets.
- Account for concurrent usage against budgets.

### Fixed
- Retry SQLite write contention within the caller’s deadline.
- Preserve plain PR note bodies when parsing Markdown sections.

## [0.11.6] - 2026-12-11

### Added
- Detect the project Hyphae space from subdirectories of a Git checkout.
- Let authorized subagents read project activity and initiative summaries with `hyphae_read`.
- Add signed `hyphae_report` inbox delivery via `BUCKLEY_HYPHAE_IDENTITY`.
- Add `buckley trust status --worktrees` for per-checkout trust status.

### Changed
- Stop mutation runs before the first model call if explicitly requested shell access is unavailable. Review and trust the specific checkout or omit the request.
- Retain `run_shell` alongside `run_verification` when granted.
- Recognize `GOOS=js` or `wasip1` paired with `GOARCH=wasm` in `run_verification`.

### Fixed
- Stabilize lease-expiry and semantic highlighting tests.

## [0.11.5] - 2026-12-11

### Added
- Add `buckley agent coord status --json` and the `graft_coord` status action.
- Let external and internal observers inspect agents, heartbeats, and locks.
- Register agents and subagents automatically with Graft.
- Store coordination data for each Git-only workspace outside the checkout.

### Changed
- Automatically lock declarations during guarded edits and fall back to a file lock when needed.
- Edit distinct functions in one file concurrently.
- Reserve optional resources at launch.
- Keep one RLM identity through retries and exclude registration from execution timeout.

## [0.11.4] - 2026-12-11

### Added
- Add opt-in `graft_coord` in Graft repos for swarms and subagents with peer messages and guarded edits in shared files.
- Add `agent swarm --entities PATH` to list declarations workers can claim.
- Add `--compact` swarm results with IDs, evidence, and usage.
- Support large tasks via verified stdin.

### Changed
- Make Buckbot split capped budgets and report skipped paths.
- Make interrupted ACP streams preserve partial output and usage.
- Make the TUI retain full consultations.
- Make the desktop check backend health and offer retry or quit.

### Fixed
- Fix Mistral tool ID collisions.

## [0.11.3] - 2026-12-11

### Added
- Add `buckley agent swarm` JSON CLI with no parent model call. It returns ordered results and evidence for up to 64 root workers.
- Add shared `--max-model-requests`, `--max-output-tokens`, and `--budget-tokens` controls to `buckbot` and `review`. `--max-output-tokens` applies per response.

### Changed
- Share one model and effort across swarm workers unless individually overridden. Default `max_concurrency` to 4, with a maximum of 8, while respecting host capacity.
- Make `economy` give each child one model request, no tools, and no plugin or container setup. It uses minimal effort by default.

### Fixed
- Keep incomplete drafts on truncation or budget exhaustion. Skip repair and critic when the request budget is spent.
- Enforce review token limits on free models when the provider supports them.
- Match pricing, capabilities, and model identity to the routed provider.
- Respect retry hints and deadlines on transient provider failures.

## [0.11.2] - 2026-12-10

### Added
- Add token allowances for one-shot runs and PR review with `--budget-tokens INPUT:OUTPUT`, priced per model. (#491)

### Changed
- Retry Google Gemini HTTP 503 responses starting at five seconds with exponential backoff and jitter and honor `Retry-After`. (#493)
- Accept provider-qualified model IDs in the TUI, use minimal reasoning when reasoning is set to off for the always-reasoning Muse Ember 1.1 OpenRouter route, and make slash-command help easier to read.
- Put the child answer in the parent chat for consultation advice and retain the full report through status and evidence.
- Reuse fixed request estimates across repeated packing passes in context projection.

## [0.11.1] - 2026-12-10

### Changed
- Allocate the shared PR review budget by shard size and give feedback disposition extra headroom. Size execution limits per shard and review PR-wide images on the primary shard.
- Keep session-facing evidence available after its producing run is pruned. Prepare evidence hashes and metadata before taking the database write lock.
- Make timing-sensitive verification checks more reliable under the race detector.

### Fixed
- Let Muse Ember 1.1 select the structured commit and PR functions automatically on OpenRouter.
- Skip one-shot reasoning retries that would repeat the same request. Keep both drafts when a lower-effort retry runs.
- Show a recovery message when a TUI consultation is still running. Keep the full report visible, bound the copy sent to the main model, and cancel waits on shutdown.
- Keep provider thought signatures attached to the current tool turn through context compaction, preventing Gemini request failures.

## [0.11.0] - 2026-12-10

### Added
- Set reasoning effort with `--effort` for CLI chat, one-shot prompts, and `agent run`. Change it in the TUI with `/effort`.
- Choose a model, reasoning effort, and spend limit when starting a TUI subagent. Use `/consult` to get an advisory report from a different model during an active response.
- Save shell output beyond the prompt preview as evidence when durable storage is configured. Report how many bytes were omitted.

### Changed
- Use verified review history to prioritize changed files and open findings in Buckbot. Reuse identical source excerpts in repair prompts.
- Record cache usage, reasoning tokens, and tool schema counts in agent-loop telemetry.

### Fixed
- Share one spend limit across parallel PR review shards and keep evidence from shards that stop early.
- Retain both public drafts and their usage when a reasoning retry runs. Report gathered evidence without another model call when a capped tool run cannot afford synthesis.

## [0.10.0] - 2026-12-10

### Added
- Generate and edit images with `buckley image` through the Gemini API.
- Use updated native model catalogs for Anthropic, Google, and OpenAI, including OpenAI Responses support for reasoning and tool continuations.

### Changed
- Enable prompt caching by default for Anthropic, OpenAI, and OpenRouter. Account for cache writes and long-context pricing in spend estimates.
- Retry empty or reasoning-only replies at lower reasoning effort and label reasoning-only results as incomplete.

### Fixed
- Keep user turns in order when Anthropic or Gemini history contains a system reminder or tool results.
- Accept parenthetical qualifiers on review verdicts that withhold approval.
- Restore file reads in Antigravity headless plan mode.

## [0.9.0] - 2026-12-01

### Added
- **Antigravity CLI (`agy`) provider backend**: Native `AgyCLIProvider` (`pkg/model/provider_agy_cli.go`) supporting chat completions, NDJSON streaming, catalog discovery, `BUCKLEY_AGY_*` configuration, and `-m agy/<model>` auto-enablement alongside one-shot `--backend antigravity|agy`.
- **Native Anthropic Messages SSE streaming & draft spooling**: True native Messages event streaming (`pkg/model/provider_anthropic_stream.go`) with thinking-block binding controls, plus in-flight one-shot text draft spooling (`cmd/buckley/oneshot_stream_draft.go`) that preserves already-accepted Anthropic stream attempts.
- **Unified runtime composition root (`pkg/runtime`)**: Consolidated tool registry, middleware, container sandboxing, project-trust-gated plugins/hooks, MCP servers, `read_roots`, and layered permission middleware across TUI, Headless, Goal, and Agent surfaces.
- **`agentloop` `StreamSink`**: Additive incremental streaming delta delivery (`pkg/agentloop/stream.go`) through `Controller.Run` without re-implementing outer loops.
- **Forge-agnostic review & PR automation (`pkg/forge`)**: Unified `Forge` interface with GitHub (`gh`), Forgejo/Gitea, and GitLab adapters (`buckley git-webhook --pr-review --forge`), incremental SHA-anchored PR reviews with finding lifecycle/reconciliation (`pkg/reviewstate`, `cmd/buckley/buckbot_incremental.go`), and Mission Control Reviews & Decisions view (`pkg/ipc/gosxui`).
- **Durable multi-worker job runner & PostgreSQL/VectorChord backends**: Lease-fenced `pkg/durability/jobrunner` (`FOR UPDATE SKIP LOCKED` / SQLite), `pkg/durability/postgres` (`buckley runner` CLI + SQL migrations), and `pkg/embeddings` hybrid BM25+RRF vector index with PostgreSQL `pgvector`/VectorChord `ReviewMemory` store.
- **Built-in MCP server (`pkg/mcp/server.go`)**: Expose Buckley tools, review history, and memory over stdio (`buckley mcp serve`) or HTTP (`buckley mcp serve --http`, plus `/mcp` on `buckley serve`).
- **Google Gemini SSE streaming & Ollama `/api/show` metadata**: Native `:streamGenerateContent?alt=sse` streaming (with plain-JSON fallback), Ollama context-length/vision probing with caching, and configurable per-provider transport rate limits.
- **Observability & storage durability**: SQLite `_txlock=immediate` WAL mode, resilient `BatchWriter`, bounded `Store.notify`, Prometheus metrics, OpenTelemetry tracing, opt-in `pprof`, and Dapr TLS/token auth.
- **Surfaces & UX polish**: Demand-driven TUI rendering and accessibility, `NO_COLOR` / `--no-color` propagation across `pkg/terminal`, multi-provider setup wizard, LSP TLS support, `buckley dream --plan`, and shell completion updates.

### Changed
- **Conversation & prompt context**: Tool-boundary-aware compaction and accurate token counting (`pkg/conversation`), plus `AGENTS.md` deduplication and instruction budget enforcement (`pkg/prompts`, `pkg/context`).
- **Tools & RLM**: `RichTool` metadata on `ProgramTool`, hardened `ExternalTool`, and cache-safe subagent reminder/delegation (`pkg/rlm`).
- **Rules & CI**: Compiled rules cache and `sync.Once` completioncheck initialization, hardened CI/CodeQL workflows, deadcode cleanup, and parallelized `headless`/`tool/builtin` test suites.

### Security
- Fail-closed Docker sandbox defaults, credential-file read/search blocking in `pkg/execmode/broker.go`, stricter `apply_patch` permissions, MCP child environment scrubbing, LSP `Content-Length` cap, and Kubernetes `SecurityContext` hardening.

## [0.8.4] - 2026-11-06

### Fixed
- Keep empty child tool scopes closed when the parent's allowed tools and the
  agent profile have no tools in common or a CLI flag requests a broader tier.
- Honor the resolved agent allowlist when granting `run_shell` through
  one-shot settings.

## [0.8.3] - 2026-11-06

### Added
- Use Claude Haiku 5.5 and Opus 5.5 directly through Anthropic, with native
  reasoning, tool continuations, and prompt-cache usage accounting.
- Set `--budget` and `--max-model-requests` on `buckley agent run`. Budgeted
  runs report conservative spend accounting and estimated provider usage.
- `permissions.allow_agent_harness` lets the model launch agent CLIs from
  `run_shell`. It defaults to `false`, which keeps the built-in deny for
  `buckley`, `codex`, `claude`, `opencode`, `aider`, `cursor-agent`, `gemini`,
  `amp` and `copilot`, also behind `env`, `sudo`, `timeout`, `nohup`, `nice`,
  `exec` and `command`. Set it to `true` in `~/.buckley/config.yaml` or a
  `--config` file to lift that deny. It applies to the TUI, ACP, one-shot runs,
  the headless and IPC runners, the gRPC ACP server, and the `goal`, `plan`,
  `execute`, `execute-task` and `experiment` commands. A repository's
  `.buckley/config.yaml` cannot set it, and no environment variable does. The
  switch opens agent launches, not self-escalation. These stay denied, as every
  `buckley` command was before: `buckley trust allow`, `deny` and `reset` and
  their aliases, `buckley goal approve`, `buckley remote tokens create` and
  `revoke`, and `buckley remote login`. The check reads command text, so it is a
  guard rail, not a sandbox. Your own rules keyed on
  `command_class: agent_harness` still apply. See docs/CONFIGURATION.md.
- `buckley pr --head <branch>` opens a PR for a branch the worktree has not
  checked out, and `-C <dir>` (alias `--dir`) runs `buckley pr` or
  `buckley commit` as if started in another repository. `-C` resolves
  `--config`, `--agent` (and `BUCKLEY_AGENT`) and relative `--context-file`
  paths against the directory you launched in, so the target repository cannot
  supply them. `buckley commit -C` commits everything staged in the target
  repository, so pair it with `--paths` when another process may be staging
  there.
- The evidence that `buckley pr` gathers for the PR text (diff, commit log, file
  list, `AGENTS.md` and `.gitattributes`) now comes from the head branch's
  commits, not the working tree, so uncommitted edits and the checked-out branch
  do not reach it. That covers what buckley collects: agent backends with
  their own read tools (`--backend codex` and `--backend claude`) can still read
  the working tree. Git 2.40 or newer reads `.gitattributes` from the head commit
  (`--attr-source`); an older git warns and reads the working tree's
  `.gitattributes`. Generated-file marks (`linguist-generated`, `-diff`) are
  looked up from the repository root, so `-C <subdir>` no longer loses them.
- `buckley pr` looks up the open PR by the head branch (`gh pr list --head`) and
  by the owner of the head repository (the push remote's), so a same-named
  branch of another repository is never edited and a fork checkout finds its
  own PR; `--head owner:branch` must name the push remote's owner. A `gh`
  failure is an error instead of "no PR", a PR without a URL is never passed to
  `gh`, and an explicit `--base` that differs from the open PR's base is
  refused. The base is read through its fully qualified ref, so a tag or local
  branch named like it cannot replace it, and with `--push=false` the PR text
  describes the remote branch the PR will hold.
- `buckley pr` resolves the head before the model call. A local-only branch is
  pushed with an explicit refspec. A remote-only branch is fetched (one
  branch, `refs/remotes/*` only, without writing `FETCH_HEAD` on git 2.29 or
  newer, so a `git pull` running in the same checkout cannot pick it up). A
  branch behind its remote reads the remote. A branch equal to its remote is not
  pushed when `--head` names it, and `--head` passes `-u` only to a branch that
  has no upstream, because another process may have the branch checked out.
  Without `--head`, the push passes `-u` unless the branch already tracks the
  remote branch of the same name. A diverged branch is refused and never
  forced.
- `buckley commit` now completes an in-progress merge, cherry-pick, or
  revert that stopped on a conflict, instead of falling back to plain
  `git commit`. It refuses when unmerged paths remain, generates a merge
  message (`merge(<scope>): Merge <source> into <target>`) that states how
  each conflict was resolved, and preserves the original message plus
  reference trailer for cherry-picks and reverts. It refuses to touch a
  rebase in progress and prints `git rebase --continue` guidance instead.
  `buckley commit --squash <base>` soft-resets to the merge-base and
  creates one generated commit for the whole range, with dirty-tree and
  protected-branch guards, a printed pre-squash `HEAD` for the reflog undo,
  and a required `--force-with-lease` to push the rewritten branch. A
  prepared `git merge --squash` message is used as extra context for a
  normal generated commit. New `buckley pr merge <n>
  [--squash|--merge|--rebase] [--admin] [--delete-branch]` generates the
  squash/merge commit title and body from the PR, refuses when required
  checks are failing or pending, and never passes `--admin` unless given.
- Review verification evidence can now run through a remote wrapper (for
  example remote-run) instead of the local sandbox. Set
  `review.verification.runner.wrapper` (or `BUCKLEY_VERIFY_WRAPPER`) to a
  shell-style argv prefix. The harness then batches each changed Go
  package's test evidence into as few remote `go test -json` invocations
  as `review.verification.runner.parallelism` (or
  `BUCKLEY_VERIFY_PARALLELISM`) allows, instead of one invocation per
  package. This targets crowded local hosts, where compile queueing alone
  turned millisecond test packages into fixed-timeout INCONCLUSIVE
  evidence. Local verification now also caps concurrency by default
  (min(4, max(1, NumCPU/4))), even without a configured wrapper. A wrapper
  or transport failure grades UNAVAILABLE/INCONCLUSIVE, never
  CONFIRMED_FAIL, as long as the configured wrapper reserves the
  trusted exit codes (0, 1, and 101 for Rust) for the wrapped command's own
  outcome. An example wrapper, `remote-run`, follows this contract: it now uses
  a dedicated reserved exit code (90) for its own remote setup failures, so a failed
  `cd` into the synced directory can never be mistaken for a real test
  failure. The trusted-exit-code check is language-aware: it accepts exit
  code 101 for a Rust/Cargo build error or test failure, not just 0 and 1.
  See docs/CONFIGURATION.md.

### Changed
- The built-in agent-launch deny no longer matches `goose`. Two tools use that
  name: the database migration tool and Block's agent CLI. A shell tool call
  that runs either one is no longer denied, with or without
  `permissions.allow_agent_harness`.
- `buckley pr` picks its base branch in a new order when you do not pass
  `--base`: `BUCKLEY_PR_BASE`, then the remote's default branch
  (`refs/remotes/<remote>/HEAD`), then `<remote>/main`, `<remote>/master` and
  `<remote>/develop`, then the same names as local branches. It used to take
  the first of `main`, `master` or `develop` that resolved locally. A
  repository whose default branch is `develop` or `trunk` now targets that
  branch, not a local `main`. A stale `refs/remotes/<remote>/HEAD` (the default
  branch was renamed after the clone) now sends PRs to the old name: refresh it
  with `git remote set-head <remote> --auto`, or pass `--base`.
  `BUCKLEY_PR_BASE` was documented but never read, so anyone who already had it
  set now gets it honored. When no base exists, `buckley pr` fails and names
  `--base` where it used to assume `main`.
- `buckley pr` runs its checks before the model call: a detached `HEAD` without
  `--head`, a missing `gh`, a non-terminal run without `--yes`, a branch with no
  commits ahead of its base, a diverged branch, and `--no-update` against an
  open PR. Most of these used to fail after the model call. A run that is not a
  dry run also fetches the head branch from the remote before it generates the
  text.
- `buckley pr` rejects a positional argument, and `buckley commit` rejects a
  flag written after a file name. Go reads flags only up to the first plain
  argument, so `buckley pr --yes feature -C /other` used to drop `-C` without a
  word and open a PR for the directory you launched in. Use `--head <branch>` to
  name a branch, and put flags before files (`--` ends the flags).
- Errors from `gh` name the command (`gh pr create`), not its arguments, so a
  PR body never lands in an error message.

### Fixed
- Load Anthropic credentials from `~/.buckley/config.env` when the process
  environment and YAML have no key.
- Generate release notes from local Git history so publication can proceed
  when the GitHub comparison endpoint is unavailable.
- The built-in agent-launch deny reads a command line the way the shell does.
  It no longer misses a launch that comes after `echo a\ #b;` or `echo $'a\'b';`,
  follows a redirection, or has a backslash and newline inside its name. A
  carriage return stays inside its word, as in the shell, instead of ending the
  command. With `permissions.allow_agent_harness` on, the same reading keeps
  `buckley goal approve`, `buckley remote login`,
  `buckley remote tokens create` and `revoke`, and the `buckley trust` writes
  denied when a startup flag has an empty or `$(...)` value, as in
  `buckley -c "" goal approve run-1`.
- `buckley trust allow --help` no longer trusts a directory named `--help`.
  `buckley trust` took its first two arguments as the subcommand and the path,
  so `-h`, `--help` and any mistyped flag became a path: run in your home
  directory, `buckley trust allow --help` stored `~/--help` as trusted. It now
  prints usage for `-h`, `--help` and `help`, before or after the path, and it
  rejects unknown flags, a second path and an empty path. `buckley trust allow ""`
  used to trust the current directory, so a script with an unset variable
  trusted whatever directory it ran in; leave the path out to mean the current
  directory. `allow` and `deny` also need an existing directory now. `reset`
  still takes any path, so `buckley trust reset ~/--help` removes a record that
  an older version stored. For a directory whose name starts with a dash, write
  `./--name` or put `--` first.
- Headless mutation runs (`--task-intent mutation`, `--persist`) no longer
  loop on "missing successful verification after the latest workspace
  change" when no check can run. Refused `run_verification` calls (for
  example `git diff --check` or `python -m unittest`) and `run_tests` calls
  in a workspace with no test framework used to count as failed tests and
  replaced the last real result. They are now recorded as unavailable and
  leave earlier results alone. Three unavailable checks in a row, made
  since the latest change, end the run as `completed_unverified`. So does a
  final answer in a workspace where no accepted check can run, after one
  question that asks whether the work is finished. That means a workspace
  that holds only text files with no doctest example, images, and project
  files that define no test, build, lint, or check: a `package.json`
  without a `test`, `build`, or `lint` script, a Makefile of plain rules,
  variables, and comments that defines no `test`, `check`, `build`, `vet`,
  or `lint` target, or Python configuration that does not name pytest.
  Any source file in any directory (hidden files and directories
  included), a `go.mod`, a `Cargo.toml`, a Makefile with an include, a
  conditional, a pattern rule, or anything else the scan does not
  recognize, or anything the scan cannot search or read counts as a check
  that might run. The `completed_unverified` outcome exits 0, reports
  `stop_reason="completed_unverified: ..."`, and adds a note to the final
  output. A real failing check that repeats four times with no workspace
  change, or ten continuations for verification reasons, end the run as
  `verification_stalled` (exit 1). The `run_verification` description and
  refusal messages now list the accepted commands, and `nice -n N` and
  `env GOWORK=off` may start one. Passing checks and real failures behave
  as before.
- `run_tests` with no path now tests every package of a Go module
  (`./...`), as it already tests the whole tree for pytest, jest, and
  cargo. It used to run `go test .`, which tests only the package in the
  current directory and failed at once with "no Go files" when the module
  root holds none, which looked like a failing test. A path you name, such
  as `.`, is still used exactly, so the `path` parameter no longer
  advertises a default of `.`, which models copied into every call. Omit it
  to test everything.

## [0.8.2] - 2026-08-17

### Fixed
- Balanced and in-depth reviews now emit. Branch, pull request, and shard
  reviews never passed the planned completion budget to the runner, so the
  request fell back to a derived ceiling of the reasoning budget plus 4096
  tokens while the prompt told the model it had 32768. The in-depth schema
  requires one coverage entry per changed file, which does not fit in the
  smaller ceiling, so those reviews were truncated and discarded. All three
  paths now pass the budget the plan already computed, as project reviews
  already did.
- A repair keeps at least the completion budget of the attempt it repairs. Text
  repair shrinks the reasoning ceiling, and the runner derives an implicit
  completion budget from that ceiling, so a repair received less room than the
  attempt whose output the gate rejected. The model could not restate the prior
  review and add the missing section, so it exchanged one required section for
  another and the repair loop did not converge.
- A review that fails validation writes its artifact again instead of
  discarding it. The artifact carries the incomplete-review banner, states that
  it is not a merge verdict, and leaves the parsed verdict empty; the approval
  gate and the GitHub post both remain unreachable on the failure path, and the
  command still exits non-zero.
- The OpenRouter privacy fallback fires when the zero-data-retention route is
  rate limited, not only when no such route exists. OpenRouter answers 429 when
  a zero-data-retention endpoint pool is saturated, and the configured
  zdr_then_data_collection_deny policy could not fire, so the request failed
  while a permitted route was free. Transient rate limits do not reach this
  check, and an explicitly pinned zero-data-retention policy is never
  downgraded.


## [0.8.1] - 2026-08-17

### Fixed
- Message history is returned in chronological order. Timestamps are stored as
  text and ordered as text, and `time.RFC3339Nano` removes trailing zeros. A
  time whose nanoseconds ended in zero serialized shorter than its neighbours,
  and the shorter string sorted after the longer one, because `Z` is above any
  digit. Messages written in the same millisecond could come back out of order,
  and `LIMIT`/`OFFSET` paging over that order could repeat or skip a row.
  Buckley now writes a fixed nine-digit fraction, and migration 20 rewrites the
  stored values.
- `GetMessages` breaks ties on the row identifier, which matches the other
  message queries and keeps paging stable.


## [0.8.0] - 2026-08-16

### Added
- Review depth modes. `--depth` selects `spot`, `balanced`, or `in-depth` for
  review commands. Balanced mode maps repository state and runs verification.
  In-depth mode adds exhaustive coverage and requires a structural impact
  section and a verification ledger section before it reports an approval.
- Opaque commit digests. Buckley records a SHA256 digest of the staged diff
  with its insertion and deletion counts. It appends `Buckley-Change-Hash` and
  `Buckley-Change-Stats` trailers so a reader can identify the exact staged
  content a message describes.
- OpenRouter privacy routing. The model manager requests a zero data retention
  (ZDR) route first. When OpenRouter reports that its guardrails leave no
  eligible endpoint, the manager retries once with a data-collection-deny
  route.
- Agent Client Protocol (ACP) lifecycle events with stable session lineage and
  per-turn identifiers.
- SQLite write-ahead log (WAL) configuration for the storage layer, with
  migration coverage.

### Changed
- Tasks declare their tools explicitly. The orchestrator validator no longer
  infers a tool set for a task that omits one.
- Model resolution reports failure. Buckley no longer selects a default model
  silently when the requested model does not resolve.
- The goal engine requires a durable ledger when it is wired, instead of
  deferring that check to the first run.
- Buckley validates the staged index before it writes a commit. A message
  generated against different content is rejected rather than applied.
- Deferred model delivery flushes exactly once, after the Controller accepts
  the response.
- `config check` reports which `config.env` sources supplied each fallback
  value.

### Security
- Buckley creates log files with 0600 permissions.


## [0.7.0] - 2026-08-13

### Added
- A shared conclusive-turn contract for production agent loops. When a safety
  guard, explicit budget, or empty provider response stops tool work after
  evidence exists, Buckley reserves a tools-disabled synthesis request when
  the declared request and cost ceilings still permit it; otherwise the turn
  exits explicitly incomplete without overshooting. Failed synthesis is never
  projected as a successful but disposable answer.
- Versioned child execution envelopes carrying run/session/task lineage and
  optional model-request, tool-call, elapsed-time, cost, and persona selections
  through local process boundaries.
- Audited read-only `exec_program` access for API-model Buckbot reviews over
  immutable review snapshots when bubblewrap is available. Program source,
  capability reads, and output are retained as review evidence.
- A shared, session-scoped agent tree for GoSX Mission Control, including
  parent/child relationships, persona, model, task, and retained terminal
  status.
- Dapr goal workflow v4 with canonical workspace identity, run-bound workers,
  version-compatible legacy activities, and idempotent terminal run
  reconciliation.
- Host-owned review evidence collection that preserves authoritative build and
  test results across validation and repair passes.
- Empirical model profiling from completed experiment runs, append-only child
  mailboxes for live parent commands, and policy-defined tool ordering for
  evidence-efficient protocols.

### Changed
- A zero-valued child budget no longer inherits the old 32-round, 96-tool, or
  300-second child ceilings. Repetition and cycle detection plus operator-wide
  emergency fuses remain active. Explicit request, tool, and time ceilings are
  all-in. Cost-bounded requests are admitted only when a conservative priced
  input/output envelope fits; a provider-reported accounting breach is retained
  but its answer and tool calls are rejected. Policy maxima also bound omitted
  values when governance requires them.
- Headless execution has one canonical approval owner. The legacy Mission
  middleware no longer creates a second client-invisible gate after a user has
  approved a tool call.
- `find_files` now evaluates repository-relative recursive globs and bounded
  brace alternatives such as `src/**/*.ts` and `**/*.{go,rs}` instead of
  matching every pattern against the basename only. File and text discovery
  validate their search roots, include tracked hidden paths such as `.github`
  while excluding `.git`, and expose continuation offsets. Each result retains
  only its requested page rather than a repository-sized hidden payload.
- OpenRouter credit-preauthorization errors that state an affordable output
  allowance are retried with a smaller completion envelope while preserving
  the exact requested model and routing. Generic payment failures remain
  final, and streams are never replayed after their first event.
- Review completion and reasoning budgets now survive validation and repair
  retries, while provider-advertised output ceilings are enforced without
  silently changing an exact model selection.
- Explicit command, environment, critic, persona, and child-contract model pins
  are applied before provider initialization and disable configured fallback
  chains for those IDs, so evaluation commands and subagents cannot silently
  substitute a different OpenRouter model. Dedicated review critics also retain
  their own reasoning effort, including when they share the primary model ID.

### Fixed
- Parallel tool batches are trimmed before dispatch to the remaining tool
  allowance, so an explicit call ceiling cannot be overshot by the final
  batch.
- Tool-capable models that emit a sole XML-style invocation while tools are
  unavailable receive one explicit corrective continuation; a repeated
  pseudo-call exits incomplete instead of being accepted as final prose.
- Buckbot preserves valid review prose while deterministically supplying an
  omitted Summary heading, so inexpensive models do not lose an otherwise
  evidence-grounded review to a purely structural omission.
- ACP, headless, goal, one-shot, builder, and RLM loops no longer discard
  gathered evidence when a harness ceiling fires or report an incomplete
  child process as completed.
- A partially completed tool batch now journals every returned prefix receipt
  before surfacing cancellation or dispatch failure. Durable retry replays that
  evidence and executes only the unresolved suffix.
- Direct subagent controls enforce session lineage before reading or mutating
  a run, including atomic validation of multi-run selectors.
- Child stdout and stderr stream into a private 32 MiB disk spool while only a
  256 KiB head/tail preview stays in memory. The complete retained transcript
  is pinned as evidence before cleanup; reaching the disk ceiling is an
  explicit incomplete failure with byte counts rather than silent truncation.
- Durable workers reject foreign run/workspace activity, old workflows can
  still attach through their versioned adapter, and report, replay, and run
  lifecycle views agree on terminal status.
- Retried durable turns deduplicate spend metrics and logical audit events;
  Dapr fan-out waits for every scheduled sibling, and deferred work remains
  resumable rather than being sealed as a terminal success.
- Bounded-yield Dapr exits now record immutable, idempotent generation facts
  and resume through deterministic `goal-<run>::resume::<n>` instances. A
  ledger-captured generation fence makes concurrent and retried schedulers
  converge on exactly one successor while terminal runs stay observation-only.
- Shared-database run-ledger appends serialize local writers and retry complete
  transactions through bounded SQLite contention, preserving event ordering,
  idempotency, and responsive cancellation instead of leaking `SQLITE_BUSY`.
- GoSX Mission Control keeps the nested agent tree reachable at desktop, tablet,
  and phone widths through native disclosures, with distinct running, starting,
  and queued status colors instead of hiding live work on narrow screens.

### Performance
- The recursive brace-glob benchmark inventories a 1,000-file tree in
  low-single-digit milliseconds on the release test host, keeping exhaustive
  review discovery cheap enough to use by default.

## [0.6.0] - 2026-08-11

### Added
- Canopy-backed repository review table of contents with file/language and
  symbol inventories, parse health, call-graph edges, complexity hotspots,
  and caller/callee anchors for important flows.
- Line-paginated `read_file` results with total-line counts, continuation
  cursors, and explicit page bounds so long files can be inspected completely
  without losing evidence to output truncation.
- Explicit review controls for total timeout and optional tool-call limits;
  repository reviews default to a 20-minute completion window.

### Changed
- Repository-wide Buckbot reviews are completion-first and have no implicit
  per-review model-turn or inspection-call cap. The normal deadline and
  governor remain safety boundaries, while cost-sensitive callers can opt in
  to `--max-tool-calls`.
- Review prompts now require a tracked-file coverage ledger, evidence section,
  and an explicit `COMPLETE` or `PARTIAL` result, using the Canopy TOC as a
  navigation map rather than a sampling limit.
- OpenAI-compatible streaming retries are limited to interruptions before the
  first event, preventing duplicated tool calls or text after a provider has
  started responding while preserving partial assistant text for recovery.

### Fixed
- Long-file review caveats caused by a single truncated read; agents can now
  follow `next_start_line` until every relevant page has been inspected.
- ACP tool-result formatting now uses the canonical model-output encoder, and
  partial stream failures no longer replay unsafe reasoning or tool-call
  fragments.

## [0.5.0] - 2026-08-11

### Added
- Adaptive Harness v1: provider-neutral progress accounting now records exact
  tool yield, including a successful `0 matches` search result.
- Governed code-mode recovery. Buckley prominently recommends the audited,
  bubblewrap-isolated `exec_program` surface after an eligible tool failure or
  repeated successful zero-yield exploration.
- Durable subagent coordination with explicit child contracts, mailbox
  steering, dependency state, workspace claims, approval posture, evidence,
  and replayable lifecycle events.
- `buckley.artifact/v1` with validation, bounded repair, tool submission,
  durable evidence, legacy migration, and deterministic terminal, Markdown++,
  JSON, SARIF, FluffyUI, and ACP projections.
- Immutable empirical model-behavior profiles in SQLite and a policy-receipted
  protocol compiler. Profiles select bounded tool scope, fanout, continuation,
  verification, typed output, and code-mode posture without model-name rules.
- Restored `buckley buckbot` as the general-purpose review agent, with local,
  repository-wide advisory, and explicitly posted PR review routes.
- Local-first Hyphae project-space discovery now gives TUI, one-shot, and ACP
  agents bounded guidance for recalling durable project decisions and lessons.

### Changed
- Buckbot reviews are completion-first and have no automatic dollar cap by
  default. An explicit CLI or configuration budget remains available for
  cost-sensitive CI and unattended runs.
- Removed the legacy Qwen-specific two-turn review clamp; configured models
  now receive the same governed review-turn budget for the selected scope.
- The TUI activity inspector now exposes subagent execution contracts:
  persona, model, tier, effort, turn cap, isolation, output schema, approval
  posture, allowed-tool count, and workspace claims.
- Search and tool telemetry preserve measured yields across TUI, ACP,
  headless, and durable-goal surfaces. Successful empty results are no longer
  presented as failed searches.
- Adaptive protocol rollout remains opt-in. Shadow mode emits receipts only;
  dynamic mode applies only explicitly versioned, measured profiles.
- Replaced the bespoke React/Vite/Bun Mission Control browser bundle with a
  server-rendered GoSX application embedded in the Buckley binary. Native HTML
  actions, HTTP-only session cookies, bounded live refresh, and the existing
  PTY transport keep browser control aligned with the daemon without a second
  client runtime.

### Performance
- The progress hot path and subagent status lookup remain allocation-free.
- Protocol compilation now materializes only the active artifact contract,
  reducing the measured allocation volume by about 9x and allocation count by
  about 11x compared with the eager-schema baseline.

## [0.4.0] - 2026-08-01

Buckley returned to a pre-1.0 version line at 0.4.0. Sections are in
reverse chronological order, not version order. Releases 1.1.0 through
2.3.0 predate 0.4.0.

### Added
- ACP sessions bridge session-scoped MCP servers into the tool registry and advertise skills as invokable slash commands.
- ACP sessions also expose model selection through session config options and report token usage after each model round.

### Changed
- The module path drops the `/v2` semantic-import-version suffix used since 2.0.0: `m31labs.dev/buckley/v2` becomes `m31labs.dev/buckley`.
- The TUI tool loop streams assistant text live as it arrives from the model, replacing the buffered full-response render with incremental transcript updates.
- The TUI, oneshot review pipeline, and RLM sub-agent and coordinator loops migrate onto the shared `pkg/agentloop.Controller` turn engine. This engine replaces four separate hand-rolled tool loops with one governed implementation.
- Config loading replaces about 30 hand-written per-section merge functions and manual environment-variable overrides with a single reflection-driven walker keyed on struct tags.
- ACP sessions stream assistant text and reasoning per token instead of buffering a full turn.

### Fixed
- Tool-call preamble text, for example "Let me check that.", now survives into persisted conversation history. The wire-format request sent back to the model also keeps this preamble, instead of dropping it.
- ACP tool kind mappings match current tool names after renames (`patch_file` to `apply_patch`, `terminal_editor` to `edit_file_terminal`).

## [2.3.0] - 2026-08-02

### Added
- Canopy-backed code analysis tools (`code_callgraph`, `code_refs`, `code_impact`) and a post-edit Go diagnostics probe that reports compile errors in the tool result.
- Tiller-compatible persona registry with persona-aware subagent spawning, model tier pins, and typed escalation denial.
- Layered glob permission policy (posture, project, user, built-in) with arbiter evaluation, credential-read denial in every mode, and an `unattended` posture that parks ask decisions.
- MCP client support: stdio servers configured under `mcp.servers` become permission-governed `mcp_<server>_<tool>` tools.
- Plugin hook contract for process plugins: sanitized telemetry event subscriptions and a pre-tool veto surface with advisory and enforcing modes.
- Model variant presets with `Alt+M` cycling, recent-model cycling with `Alt+R`, `/undo` and `/redo` over shadow-git snapshots, a run-tree session navigator, `buckley session export`, and `buckley models refresh`.
- Shared turn engine (`pkg/agentloop.Controller`) driving the experiment, builder-agent, and headless loops with uniform projection, usage accounting, governor checks, and run-ledger events.
- `buckley attach` joins a running session over loopback gRPC: list sessions, stream events, and send input from a second terminal.
- ACP client permission flow: editors receive `session/request_permission` before any non-read-only tool runs.

### Changed
- ACP wire compliance: `currentModeId` field name, diff content always carries `path` and `newText` without trimming or truncation, custom extensions moved under underscore-prefixed methods, and tool kind and title maps match the real tool names.
- Headless turns record tool exchanges into conversation history and persist them as they land.

### Fixed
- Continuation window survives compaction: the represented prefix stays byte-identical, commits carry the full request fingerprints, and restore accepts caller-shaped model identities.

## [2.2.0] - 2026-08-01

### Added
- Tree-sitter syntax highlighting for supported fenced code blocks in terminal chat.
- Multiline chat input with `Shift+Enter` and copying of the latest code block with `Alt+C`.

### Changed
- Conversation projection uses a bounded search to retain the largest context that fits each provider request budget.
- BuckBot allocates focused verification calls to the changed package targets, including sharded reviews.

### Fixed
- Quiet BuckBot reviews no longer emit terminal progress spinners.
- BuckBot review guidance prevents a root-level Go test from standing in for nested changed packages.

## [2.1.0] - 2026-07-29

### Added
- Pluggable, token-budgeted pull-request context providers with native Hyphae knowledge enrichment.
- A Qwen 3.7 Plus review profile with adaptive thinking budgets and deterministic workflow-provenance analysis.

### Changed
- Buckbot curates supporting review context separately from protected diffs, immutable CI evidence, changed-file coverage, and feedback identifiers.
- Pull-request shard cost projections account for curated provider and repository context.

### Fixed
- Manual release dispatches validate the checked-out tag commit rather than the workflow event SHA.
- Review output limits preserve final-answer headroom in addition to provider reasoning tokens.
- Schema-only repair attempts preserve demonstrated findings and their severity-based verdict disposition.

## [2.0.0] - 2026-07-28

### Breaking
- The Go module and all import paths now use the semantic-import-versioned `m31labs.dev/buckley/v2` path.
- Removed legacy UI import-path mirrors and obsolete shell-mode helpers. External UI integrations must migrate to the canonical `pkg/ui/...` surfaces or remain on v1.6.1 while migrating.
- Consolidated terminal behavior around the current `pkg/ui/terminal`, `pkg/ui/tui`, and retained component APIs.

### Added
- Live OpenRouter catalog refresh and fuzzy model selection during an active chat.
- Steering, queued input, interrupt handling, durable provider threads, and asynchronous subagent progress.
- Canopy-first branch and project review context with compact prompts and repository-health reporting.
- FluffyUI terminal rendering and an accepted staged path for a GoSX browser/desktop client.
- Filesystem-discovered agent profiles, skills, named subagents, scoped tool tiers, and invocation previews.
- Project chat-check suites with artifacts, JUnit reports, health checks, and scenario inspection.
- Top-level `doctor`, `info`, and `skills` inspection surfaces with expanded agent initialization, discovery, and run workflows.
- Sharded pull-request review with bounded concurrency, projected cost, full high-signal coverage, and a governed posting gate.

### Changed
- Interactive tool execution continues until completion while remaining sequential and visible as a persistent event stream.
- Provider-supplied reasoning and tool results render as durable progress entries instead of transient status messages.
- Project reviews use bounded structural sampling to reduce elapsed time and token spend.
- Buckbot uses `qwen/qwen3.7-plus` with low, medium, or high reasoning selected from the governed change size.
- `codex/auto` scales Buckbot from Luna to Terra to Sol as review size increases. Luna uses xhigh reasoning for small diffs. Sol uses medium reasoning to avoid a long latency tail. Exact model overrides remain fixed.
- Pull request reviews stay local unless the caller uses `--post`.
- One-shot commit, PR, and review flows use focused command surfaces with governed Codex and API backends.
- The TUI, ACP, experiment, and task-workspace paths are split into smaller components while preserving behavior.
- Terminal input, search, file-picker, status-bar, and chat wrapping are rune-aware.

### Fixed
- OpenRouter requests now gate optional fields by each model's advertised parameters.
- Tool JSON schemas declare concrete nested item types accepted by Moonshot/Kimi providers.
- Unrestricted one-shot sessions no longer collapse into an empty tool allowlist.
- Task workspace discovery prefers the requested repository instead of an unrelated ancestor checkout.
- Reviews now enforce hard model-call deadlines, stop evidence collection by change size, and reserve time for final synthesis.
- Reviews now cap verification commands and prevent duplicate work before the command deadline.
- Reviews now stop Canopy context collection when the review deadline expires.
- GitHub reviews preserve valid line comments after one invalid comment rejects a batch.
- GitHub reviews show Canopy structural metrics and collapse detailed evidence for easier scanning.
- Pull-request context binds every operation to the resolved repository and immutable base/head revisions, validates exact changed-file manifests, and fails closed on incomplete CI evidence.
- Oversized GitHub diffs reconstruct through the paginated files API, with explicit unavailable-file evidence and immutable local fallback for throttled requests.
- Review repair preserves exact evidence, rejects speculative findings, bounds critic and verification work, and revalidates the target before posting.
- Retry backoff cap coverage is deterministic rather than dependent on scheduler timing.

### Release
- Tag pushes and manual releases share strict semantic-tag, vanity-path, preflight, and post-install verification.

## [1.6.1] - 2026-06-17

### Fixed
- Removed a stray external harness name from an invalid agent-spec test fixture.

## [1.6.0] - 2026-06-17

### Added
- Buckley-native agent spec validation and inspection via `buckley agent check` and `buckley agent show`.
- Agent specs now describe personas, model roles, runtime drivers, tool tiers, rule packs, sandbox policy, terminals, and subagents without importing another harness's conventions.
- Arbiter fact contract catalog via `buckley rules facts` for inspecting Buckley policy domains and available rule inputs.

## [1.5.0] - 2026-06-17

### Added
- TUI chat now shows animated elapsed process indicators while waiting on model API calls and tool executions.

### Changed
- Default OpenRouter chat, planning, review, and interactive execution model is now `z-ai/glm-5.2`.
- Default curated premium reasoning candidates now include `z-ai/glm-5.2`, `moonshotai/kimi-k2.7-code`, and `qwen/qwen3.7-max`.
- Live-gated multi-turn headless harness coverage now defaults to `xiaomi/mimo-v2.5-pro`.

## [1.4.1] - 2026-06-17

### Fixed
- Release workflow now keeps generated Homebrew Cask and Scoop manifests in the GoReleaser `dist` output instead of trying to push them directly to protected `main`.

## [1.4.0] - 2026-06-17

### Added
- Live-gated `qwen/qwen3.6-flash` multi-turn headless harness test under `tests/live` for validating real OpenRouter chat continuity when credentials are available.
- `buckley review --scope worktree|branch|changes` for explicit review context selection across branch commits, local changes, and combined worktree state.

### Changed
- `buckley review` now reports the selected review scope in prompts and includes local changed files in worktree-scope file lists.
- GoReleaser metadata now describes Buckley as a governed AI agent harness rather than a generic terminal assistant.

### Fixed
- TUI and headless chat sessions now persist assistant tool-call messages and tool response correlation metadata so multi-turn tool conversations survive reconnects, resumes, and API-driven session reloads.
- SQLite session storage now round-trips `tool_calls`, `tool_call_id`, and tool `name` fields for model-visible chat history.

## [1.3.0] - 2026-05-25

### Changed
- Go module and import paths migrated to `m31labs.dev/buckley`.

## [1.2.0] - 2026-05-23

### Added
- OpenRouter request support for fallback model lists, provider routing preferences, response formats, service tiers, seeds, session IDs, metadata, traces, parallel tool calls, cache control, and expanded reasoning controls.
- OpenRouter `reasoning_details` preservation across streaming, conversation history, SQLite storage, ACP, headless, one-shot, RLM, and TUI tool-call loops.
- Storage migration for persisted assistant reasoning details.

### Changed
- Default OpenRouter chat, planning, review, and interactive execution model is now `qwen/qwen3.6-max-preview`.
- Default utility model, including commit generation, is now `qwen/qwen3.6-flash`.
- Arbiter model routing now selects the Qwen OpenRouter default and routes `qwen/` model IDs through OpenRouter.
- Non-OpenRouter provider normalization strips unsupported reasoning metadata while preserving reasoning-only assistant text as content.

### Fixed
- `buckley -p -m <model>` now honors the explicit model override through one-shot execution resolution.
- Multi-turn tool-call chats now carry assistant reasoning details forward instead of dropping them between turns.

## [1.1.0] - 2026-04-05

### Added
- Arbiter-governed runtime wiring across one-shot CLI, TUI, ACP, and headless execution paths.
- Shared runtime prompt assembly that folds together base system instructions, discovered repo guidance (`AGENTS.md`, `CLAUDE.md`, `.claude/instructions.md`), project context, working directory, and skill descriptions.
- Governed tool filtering so exposed tool pools now respect runtime policy, task type, role, and skill-level allowlists before model invocation.
- Anthropic tool calling support, including assistant `tool_use` emission and `tool_result` round-tripping.
- Runtime model utilities for phase-aware model resolution, reasoning effort selection, and coarse model-tier inference.
- Release coverage for governed tool exposure, runtime prompt assembly, Anthropic tool translation, and unqualified routed model IDs.

### Changed
- `buckley -p` now runs through the same tool-using runtime loop as ACP sessions instead of a text-only one-shot path.
- ACP prompt construction now uses the shared runtime prompt builder and default rules engine bootstrap.
- TUI execution now resolves execution models, tool pools, and reasoning effort through Arbiter-backed runtime helpers.
- Headless approval gating now consults Arbiter risk/approval policy before falling back to legacy policy logic.
- README and release metadata now describe Buckley as a governed agent harness rather than a basic chat shell.

### Fixed
- ACP protobuf descriptors were regenerated, resolving the panic that previously broke ACP-related test packages.
- Config, docs hierarchy, and complexity-tool regressions that blocked `./scripts/test.sh`.
- Routed raw model IDs now resolve correctly for capability checks and tool/reasoning support lookups.

## 1.0.0 - 2026-01-04

No git tag exists for this release; the version jumped directly from
here to 1.1.0.

### Added
- Multi-agent coordination system with conflict-aware scheduling.
- Headless mode for CI/CD automation and non-interactive environments.
- MCP integration for enhanced model communication.
- Parallel agent execution for concurrent task processing.
- Ollama provider for local model runs.
- Mobile web UI for remote access and control.
- Experiment CLI for parallel comparisons and replay.
- Intelligent planning workflow with brainstorm, refine, and commit actions.
- Agent Communication Protocol (ACP) with Mission Control UI.
- Multi-suggestion editor workflow with HTTP proxy support.
- Personality system with YAML-based persona definitions and phase-based activation.
- Skill system with bundled workflow playbooks.
- Semantic search and RAG with embeddings-based code search via OpenRouter.
- TODO system with SQLite persistence and auto-checkpointing for large plans.
- Shell and index telemetry events for command history tracking.
- Network transport logging for debugging API interactions.
- Reasoning support for models that provide chain-of-thought.

### Changed
- SQLite now uses WAL mode with 5s busy timeout and connection pooling.
- Improved context injection with viewmodel assembler.
- Enhanced tool validation before execution.

### Fixed
- Flaky streaming test race condition in model package.
- Content parsing issues in conversation handling.
- Tool call validation preventing invalid executions.

### Security
- IPC/ACP servers disabled by default (opt-in for remote scenarios).
- Default binding to localhost unless explicitly overridden.
- Token/basic auth available for IPC.
- Telemetry is local-only by default.
- Plugin discovery limited to local paths only.

[Unreleased]: https://github.com/odvcencio/buckley/compare/v0.16.2...HEAD
[0.16.2]: https://github.com/odvcencio/buckley/compare/v0.16.1...v0.16.2
[0.16.1]: https://github.com/odvcencio/buckley/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/odvcencio/buckley/compare/v0.15.1...v0.16.0
[0.15.1]: https://github.com/odvcencio/buckley/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/odvcencio/buckley/compare/v0.14.2...v0.15.0
[0.14.2]: https://github.com/odvcencio/buckley/compare/v0.14.1...v0.14.2
[0.14.1]: https://github.com/odvcencio/buckley/compare/v0.14.0...v0.14.1
[0.14.0]: https://github.com/odvcencio/buckley/compare/v0.13.1...v0.14.0
[0.13.1]: https://github.com/odvcencio/buckley/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/odvcencio/buckley/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/odvcencio/buckley/compare/v0.11.9...v0.12.0
[0.11.9]: https://github.com/odvcencio/buckley/compare/v0.11.8...v0.11.9
[0.11.8]: https://github.com/odvcencio/buckley/compare/v0.11.7...v0.11.8
[0.11.7]: https://github.com/odvcencio/buckley/compare/v0.11.6...v0.11.7
[0.11.6]: https://github.com/odvcencio/buckley/compare/v0.11.5...v0.11.6
[0.11.5]: https://github.com/odvcencio/buckley/compare/v0.11.4...v0.11.5
[0.11.4]: https://github.com/odvcencio/buckley/compare/v0.11.3...v0.11.4
[0.11.3]: https://github.com/odvcencio/buckley/compare/v0.11.2...v0.11.3
[0.11.2]: https://github.com/odvcencio/buckley/compare/v0.11.1...v0.11.2
[0.11.1]: https://github.com/odvcencio/buckley/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/odvcencio/buckley/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/odvcencio/buckley/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/odvcencio/buckley/compare/v0.8.4...v0.9.0
[0.8.4]: https://github.com/odvcencio/buckley/compare/v0.8.3...v0.8.4
[0.8.3]: https://github.com/odvcencio/buckley/compare/v0.8.2...v0.8.3
[0.8.2]: https://github.com/odvcencio/buckley/compare/v0.8.1...v0.8.2
[0.8.1]: https://github.com/odvcencio/buckley/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/odvcencio/buckley/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/odvcencio/buckley/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/odvcencio/buckley/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/odvcencio/buckley/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/odvcencio/buckley/compare/v2.3.0...v0.4.0
[2.3.0]: https://github.com/odvcencio/buckley/compare/v2.2.0...v2.3.0
[2.2.0]: https://github.com/odvcencio/buckley/compare/v2.1.0...v2.2.0
[2.1.0]: https://github.com/odvcencio/buckley/compare/v2.0.0...v2.1.0
[2.0.0]: https://github.com/odvcencio/buckley/compare/v1.6.1...v2.0.0
[1.6.1]: https://github.com/odvcencio/buckley/compare/v1.6.0...v1.6.1
[1.6.0]: https://github.com/odvcencio/buckley/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/odvcencio/buckley/compare/v1.4.1...v1.5.0
[1.4.1]: https://github.com/odvcencio/buckley/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/odvcencio/buckley/compare/v1.3.0...v1.4.0
[1.3.0]: https://github.com/odvcencio/buckley/releases/tag/v1.3.0
[1.2.0]: https://github.com/odvcencio/buckley/releases/tag/v1.2.0
[1.1.0]: https://github.com/odvcencio/buckley/releases/tag/v1.1.0
