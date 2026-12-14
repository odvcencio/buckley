# Buckley Configuration Reference

Complete reference for all configuration options.

## Configuration Hierarchy

Buckley loads configuration in this order (later sources override earlier):

```
1. Built-in defaults
   ↓
2. User config: ~/.buckley/config.yaml
   ↓
3. Project config: ./.buckley/config.yaml
   ↓
4. Environment variables (highest priority)
```

## Configuration Files

| Path | Purpose |
|------|---------|
| `~/.buckley/config.yaml` | User-wide settings |
| `./.buckley/config.yaml` | Project-specific overrides |
| `~/.buckley/config.env` | Environment variables (sourced on load) |
| `~/.buckley/buckley.db` | SQLite database (sessions, history). Override with `BUCKLEY_DB_PATH` or `BUCKLEY_DATA_DIR`. |
| `~/.buckley/buckley-acp-events.db` | ACP event store (when `acp.event_store=sqlite`). Override with `BUCKLEY_ACP_EVENTS_DB_PATH` or `BUCKLEY_DATA_DIR`. |
| `~/.buckley/remote-auth.json` | CLI remote login session cookie jar. Override with `BUCKLEY_REMOTE_AUTH_PATH` (or `BUCKLEY_DATA_DIR`). |
| `~/.buckley/checkpoints/` | JSON checkpoints. Override with `BUCKLEY_CHECKPOINTS_DIR` (or `BUCKLEY_DATA_DIR`). |
| `./.buckley/logs/` | Default log directory. Override with `BUCKLEY_LOG_DIR`. |

## Quick Start Examples

### Minimal Configuration

```yaml
# ~/.buckley/config.yaml
models:
  planning: anthropic/claude-sonnet-5-5
  execution: anthropic/claude-sonnet-5-5
  review: anthropic/claude-sonnet-5-5
```

### Project-Specific Configuration

```yaml
# ./.buckley/config.yaml
orchestrator:
  trust_level: balanced
  max_self_heal_attempts: 5

approval:
  mode: auto
  trusted_paths:
    - ./src
    - ./tests
```

## Configuration Sections

### models

Model selection for different workflow phases.

```yaml
models:
  # Primary models for each phase
  planning: z-ai/glm-5.4
  execution: z-ai/glm-5.4
  review: moonshotai/kimi-k3.1-pro

  # Default provider when model prefix doesn't specify
  default_provider: openrouter  # openrouter | openai | anthropic | google | codex

  # Reasoning effort level
  reasoning: medium  # off | low | medium | high | xhigh | "" (auto-detect)

  # Vision model fallback chain (tried in order)
  vision_fallback:
    - openai/gpt-5-nano
    - google/gemini-3-flash

  # Model fallback chains for resilience
  fallback_chains:
    anthropic/claude-sonnet-5-5:
      - anthropic/claude-3-haiku
      - openai/gpt-6-luna

  # Utility models for lightweight tasks
  utility:
    commit: qwen/qwen3.8-flash
    pr: qwen/qwen3.6-flash
    compaction: qwen/qwen3.6-flash
    todo_plan: qwen/qwen3.6-flash
```

**Defaults:**

| Field | Default |
|-------|---------|
| `planning` | `z-ai/glm-5.4` |
| `execution` | `z-ai/glm-5.4` |
| `review` | `z-ai/glm-5.4` |
| `default_provider` | `openrouter` |
| `reasoning` | `""` (auto-detect) |
| `utility.commit` | `qwen/qwen3.8-flash` |
| `utility.pr` | `qwen/qwen3.6-flash` |
| `utility.compaction` | `qwen/qwen3.6-flash` |
| `utility.todo_plan` | `qwen/qwen3.6-flash` |

### adaptive_protocol

Adaptive protocol compilation is opt-in. It consumes empirical, versioned
model facts and produces an auditable receipt. It never uses a provider or
model name as a privilege rule.

```yaml
adaptive_protocol:
  # legacy leaves the current runtime unchanged.
  # shadow records a receipt but does not apply it.
  # dynamic applies only a pinned profile or immutable SQLite profile.
  mode: shadow # legacy | shadow | dynamic
  policy_version: adaptive-protocol-v1
  auto_code_mode: false
  max_fanout: 4

  profiles:
    example/model:
      version: eval-2026-08-11
      class: frontier # weak | balanced | frontier
      sample_size: 120
      confidence: 0.95
      measured_at: 2026-08-11T00:00:00Z
      tool_calls: true
      native_json_schema: true
      parallel_tool_calls: true
      continuation: true
      code_mode: true
      context_window_tokens: 131072
      safe_visible_tool_count: 8
      tool_reliability: 0.95
      structured_output_reliability: 0.96
      parallel_call_reliability: 0.93
      continuation_reliability: 0.94
```

The default configuration does not apply a protocol. Use `shadow` to inspect
receipts first. Dynamic mode narrows tools and caps work from profile facts.
Automatic read-only code mode still requires a policy decision and a working
bubblewrap sandbox. Set `BUCKLEY_ADAPTIVE_PROTOCOL_MODE` to override `mode`.
This adaptive-session setting does not disable Buckbot's audited read-only code
mode over immutable API review snapshots.

### buckbot

Buckbot is the general-purpose review runtime used by `buckley buckbot`,
`buckley review`, and `buckley review-pr`.

```yaml
buckbot:
  model: deepseek/deepseek-v4-pro-0813
  critic_model: qwen/qwen4-max
  reasoning: auto
  openrouter_privacy_fallback: zdr_then_data_collection_deny
  per_review_budget_usd: 0 # 0 means no automatic per-review dollar ceiling
  budget_per_kloc_usd: 0.10 # added to per_review_budget_usd per 1,000 changed lines (see below)
  max_review_budget_usd: 0  # optional ceiling for the scaled budget; 0 means none
  host_evidence_timeout_seconds: 0 # cap on host verification before the model runs; 0 = half the time left
  generated_globs: []       # e.g. ["client/js/bootstrap*.js", "dist/**"]; summarized, not reviewed line by line
  monthly_budget_usd: 0    # 0 means no configured monthly dollar ceiling
  max_review_iterations: 0 # adaptive
  max_tool_calls: 0         # 0 means unlimited; set for expensive-model experiments
  max_validation_attempts: 2
```

The default Buckbot model is DeepSeek V4 Pro 0813 through OpenRouter. The
OpenRouter account or guardrail must permit an eligible DeepSeek endpoint;
Buckley fails closed with the provider's privacy/guardrail error when no such
endpoint is available.

`openrouter_privacy_fallback: zdr_then_data_collection_deny` is an explicit
opt-in compatibility mode. Buckley first requests a ZDR endpoint. If OpenRouter
returns its policy-filtered 404 before inference, Buckley retries once with
`provider.data_collection: deny`. This is not equivalent to ZDR and should not
be used when strict zero retention is mandatory. The retry never occurs for a
request that already supplied an explicit privacy policy.

Requests outside a Buckbot runtime do not add `provider.zdr` or
`provider.data_collection: deny`. OpenRouter account and guardrail policies still apply and
cannot be relaxed by a request. If OpenRouter returns `404` with “no endpoints
available” and mentions guardrails or data policy, check Settings → Privacy and
Guardrails for ZDR, data-collection, provider, and model allowlists. A model
with no ZDR-compatible endpoint cannot run while the account enforces ZDR;
choose a compatible model or change that account policy deliberately.

### review.verification.runner

```yaml
review:
  verification:
    runner:
      wrapper: ["remote-run"]
      parallelism: 2
      timeout: 10m
```

The review harness runs build and test verification against an immutable
snapshot of the reviewed change. On a crowded, shared host, a fast `go
test` can queue for minutes behind unrelated compiles. The harness then
reports a fixed timeout and INCONCLUSIVE evidence, not a real result.

`wrapper` is a shell-style argv prefix. Set it to route verification to a
remote host instead of the local sandbox. With `wrapper` set, the harness
runs this command:

```text
<wrapper...> <snapshot-dir> <argv...>
```

The wrapper owns three things:

- Moving the immutable snapshot directory to wherever it builds and tests.
  For example, a `remote-run` script can sync it to a remote host over ssh.
- Running `<argv...>` there.
- Relaying the real command's exit code back to the harness.

A well-behaved wrapper must reserve exit codes 0 (pass) and 1 (a Go,
Python, or npm build/test failure) -- and 101 for Rust, see below -- for
the wrapped command's own outcome. It must never let its own setup or
transport failures exit with one of those codes; an example wrapper,
`remote-run`, follows this rule with a dedicated reserved exit code (90) for its own
pre-command setup failures, so bash's default `&&`-chain propagation can
never make one of those look like a real test failure. The harness trusts
this contract; it cannot distinguish a wrapper that violates it from a
real result.

The harness batches verification requests for the same language and kind
across changed packages. It groups them into as few remote `go test -json`
invocations as `parallelism` allows, instead of one invocation per package,
and parses each package's PASS or FAIL from the JSON event stream. An
empty `wrapper` (the default) keeps verification local.

`parallelism` caps concurrent verification commands. This applies to
batched remote invocations when `wrapper` is set, and to individual local
commands otherwise. Zero (the default) uses `min(4, max(1, NumCPU/4))`.
This default applies even without a configured wrapper, so local
verification never runs more concurrent build or test processes than the
host can schedule at once.

`timeout` caps each verification command, or each batched wrapper
invocation that covers several packages. Zero keeps the existing per-call
default locally. With `wrapper` set, zero instead scales up to 10 minutes,
since one remote invocation can cover many packages.

A wrapper or transport failure grades the affected evidence UNAVAILABLE or
INCONCLUSIVE, never CONFIRMED_FAIL, provided the wrapper honors the exit
code contract above. This rule covers:

- An unreachable remote host (for example ssh down).
- A failed file sync (for example an rsync error).
- Any exit code other than the ones a real test run produces: 0 for pass,
  1 for a build or test failure (`go test`, `pytest`, `npm test`), or 101
  for a Cargo build error or test failure (Rust's default panic code).

An infrastructure fault is not evidence that the reviewed change is broken.

Environment overrides:

- `BUCKLEY_VERIFY_WRAPPER` sets `wrapper`. Shell-split the value into an
  argv (for example `"remote-run --node-modules"`). An empty value
  leaves a configured wrapper unchanged.
- `BUCKLEY_VERIFY_PARALLELISM` sets `parallelism`. Use a positive integer.
  Buckley ignores zero or negative values.
- `BUCKLEY_VERIFY_TIMEOUT` sets `timeout`. Use a positive Go duration (for
  example `10m`). Buckley ignores zero, negative, or unparseable values.

#### Local-vs-remote evidence parity

The remote wrapper path can report fewer PASS results than the local
sandbox path for the same review. An investigation against a real pull
request found three real bugs in this harness (all fixed) and one
unavoidable environment difference (documented, not a bug):

1. **Wrong sync root for a single package (fixed).** An earlier version
   passed the target package's subdirectory, not the snapshot root, as
   the wrapper's `<snapshot-dir>`. A wrapper that syncs only files
   tracked under `<snapshot-dir>` (as a `remote-run` script's `git ls-files -co`
   does) then never syncs go.mod, Cargo.toml, pyproject.toml, or
   package.json, all of which live above the package directory, so the
   remote command failed immediately with an error like "go.mod file not
   found in current directory or any parent directory" -- and, because
   `go` also returns exit code 1 for that failure, the harness's own
   trusted-exit-code check let it through as a false CONFIRMED_FAIL
   instead of grading it INCONCLUSIVE. The harness now always syncs the
   snapshot root and changes into the target package remotely instead.
2. **A large package's output could truncate a later package's result
   out of a batch (fixed).** `go test -json` emits one JSON event per
   line of ordinary test output, not only failures, and a batch shares
   one buffer across every package in its chunk. A big package's own
   terminal pass/fail event can be scheduled late in the interleaved
   stream; if the buffer filled first, the harness correctly (but
   needlessly) graded that package UNAVAILABLE even though it had
   actually passed. The batch output buffer is now sized for this case
   (32MiB) instead of the 1MiB that reproduced it.
3. **A real Rust failure could grade UNAVAILABLE instead of
   CONFIRMED_FAIL (fixed).** The trusted-exit-code check originally
   accepted only 0 (pass) and 1 (a `go test`/`pytest`/`npm test`
   failure) for every language. Cargo does not follow that convention:
   `cargo build`/`cargo test` report a real compile error or test panic
   with exit code 101, Rust's default panic code, not 1. A genuine Rust
   failure through the wrapper was therefore classified as an untrusted
   transport result. The trusted-exit-code check is now language-aware
   and also accepts 101 for Rust.
4. **Environment differences (not a bug; local and remote are not, and
   are not meant to be, identical sandboxes).** The local native-Go
   sandbox path runs with `GOTOOLCHAIN=local`, `GOPROXY=off`,
   `GOSUMDB=off`, `CI=true`, and an isolated `HOME`/`GOCACHE` (see
   `reviewsandbox.ToolEnvironment`); Codex is never invoked either way
   for Go. The remote wrapper path instead inherits the remote host's
   normal environment plus what the wrapper itself sets -- in the
   investigated setup, the example `remote-run` wrapper exports
   `GOWORK=off`, `GOFLAGS=-p=8`, and `GOMAXPROCS=8`, prepends its own
   Go/TinyGo toolchain directories to `PATH`, and runs the command under
   `nice -n 19 ionice -c 3` so it never competes with interactive work on a
   shared host. In this
   investigation, `codex CLI version` was not a relevant factor (the Go
   wrapper path never invokes Codex), and the observed evidence gaps
   traced fully to bugs 1 and 2 above, not to `nice`/`ionice` scheduling
   or to a missing `.git` -- the example `remote-run` wrapper's plain sync never
   includes `.git` (see `--with-git` below), but no buckley package in this
   investigation actually required one to build or test successfully.

An option such as `remote-run --with-git` gives the remote copy a real
`.git` for code that does need one -- `git describe`, `git rev-parse
--show-toplevel`, a test fixture that expects to be inside a real
repository -- at the cost of an extra shallow clone, bundle, transfer,
and remote unpack. It is opt-in and not wired into this harness by
default, since no package encountered here needed it; it exists for
other callers (for example gosx, which hit exactly this class of failure
in `cmd/gosx` and `perf/ouroboros`).

### oneshot

```yaml
oneshot:
  mode: classic
  data_policy: none # none (default), zdr, or deny
  allow_shell: false # offer run_shell to trusted-project mutation one-shots; see docs/CLI.md
  # Optional one-shot caps. Zero or unset means no cap.
  max_tool_calls: 0
  max_elapsed: 0s        # for example 90m
  max_output_tokens: 0
  budget_usd: 0
  budget_tokens: 2M:200k # optional token allowance, priced for the run's model; unset means none
```

The cap keys match the one-shot flags `--max-tool-calls`, `--max-elapsed`,
`--max-output-tokens`, `--budget` and `--budget-tokens`; a flag overrides its key. Nothing is capped by
default, including read-only intent and the durable goal engine. The distant
`agent_controller.emergency_fuse` (500 model requests, 2,000 tool executions, 6 hours)
still bounds runaway runs; raise or zero it to remove that bound. The model stream's
first-content wait is `providers.openai_compatible.stream_first_content_timeout`,
which is off (0) by default, so slow-thinking models are not cut off.

A token allowance (`--budget-tokens <input>:<output>` or `oneshot.budget_tokens`)
caps spend relative to the model's price. Each part is a number with an optional `k`
or `m` suffix, such as `2M:200k` or `1.5m:250k`; in YAML you can also write
`{input: 2000000, output: 200000}`. Buckley prices the allowance at the model's full
prompt and completion rates per million tokens (no cache discount), prints the
result once on stderr, and uses it as the dollar cap. `2M:200k` is $12.00 on a
$4/$20 model and $0.30 on a $0.10/$0.50 model. If the model has no known price,
Buckley stops and asks for `--budget`. When a dollar cap and a token allowance both
apply, the smaller dollar amount wins.

`data_policy` controls whether `buckley commit` and `buckley pr` (the one-shot
`api` backend) attach OpenRouter privacy fields or enforce the durable-goal
model-data-policy contract. The default, `none`, is a plain pass-through: no
`provider.zdr`/`provider.data_collection` field, no contract check — the same
behavior described above for "requests outside a Buckbot runtime". Before
2026-09-04 this backend unconditionally forced `provider.zdr: true` (falling
back to non-ZDR `data_collection: deny` only for a recognized-OSS-licensed
workspace), which routinely broke ordinary commits with OpenRouter's
policy-filtered 404 or an `invalid_policy_contract` validation failure when
the bound contract didn't hold. Set `data_policy: zdr` or `data_policy: deny`
to opt back into that stricter, contract-enforced behavior; both require the
workspace to carry recognized OSS license evidence and fail closed otherwise.
This setting is independent of `buckbot.openrouter_privacy_fallback` above.

### Coordinated execution (legacy mode key: `rlm`)

`execution.mode: rlm` selects Buckley's experimental coordinator–worker
execution path. The `rlm` mode and configuration namespace are retained for
compatibility with earlier builds; the operator-facing name is coordinated
execution.

```yaml
execution:
  mode: rlm # classic | rlm (legacy mode key for coordinated execution)

rlm:
  coordinator:
    model: ""                 # empty keeps the runtime default/router choice
    max_iterations: 10
    max_tokens_budget: 0      # runtime default currently 100000
    max_wall_time: 10m
    confidence_threshold: 0.95 # guidance only, not verification
    stream_partials: true      # publish coordinator progress; not text-token streaming
  sub_agent:
    model: ""          # empty keeps routed/default worker model selection
    max_concurrent: 3
    timeout: 5m
  scratchpad:
    max_entries_memory: 1000
    max_raw_bytes_memory: 52428800
    eviction_policy: lru  # valid: lru or fifo
    default_ttl: 1h
    persist_artifacts: true
    persist_decisions: true
  tiers:
    light:
      models: ["qwen/qwen3.7-max", "qwen/qwen3.6-flash"]
      max_cost_per_million: 3.0
      min_context_window: 16000
      prefer: ["cost", "quality"]
      requires: []
```

Coordinated execution has two deliberately distinct topologies. ACP requests
selected through the legacy `rlm` mode key use the full coordinator–worker
runtime: the coordinator prompt uses context, delegates bounded missing work,
reads scratchpad summaries, and synthesizes the final answer. Those requests
use the coordinator, worker, and scratchpad settings (subject to the
compatibility notes below). The dispatcher owns admission, routing, worker
concurrency, and cooperative deadlines.

CLI plan execution selected by `execution.mode: rlm` uses the runner's
host-bound worker-batch path. It calls `Runtime.ExecuteTasks` for routed worker
dispatch, then the host records task state and runs verification. Its worker,
routing, tier, timeout, and policy settings are active, but it does not run the
coordinator iteration/synthesis loop, read coordinator scratchpad summaries, or
persist a coordinator `set_answer` result. This distinction is intentional; it
does not change the retained `rlm` compatibility namespace.

Important trust boundaries:

- `coordinator.confidence_threshold` is prompt/context guidance. Model
  confidence is not verification, and incomplete evidence is not accepted as a
  completed task.
- `coordinator.stream_partials` controls coordinator progress publication to
  registered iteration hooks and `rlm.iteration` telemetry. `false` suppresses
  those progress publications; it does not enable or disable text-token
  streaming, terminal results, incomplete diagnostics, budget warnings, or
  termination telemetry.
- `sub_agent.timeout` starts after admission/concurrency/rate queueing, uses
  one cooperative active-worker deadline across retries, and remains bounded by
  the parent context. It is not hard preemption of a blocked process.
- Scratchpad persistence stores coordinator answer-state decisions and public
  artifact references as durable-only decision/artifact rows; they are not
  reintroduced into live coordinator summaries. Ordinary worker analysis, raw
  scratchpad keys, prompts, and transient tool context are not promised as
  durable raw evidence.
- `scratchpad.eviction_policy` accepts `lru` and `fifo` only, with
  case/whitespace normalized by runtime config. Unknown values are rejected at
  config validation time rather than silently behaving like FIFO.
- `tiers` is an optional public mirror of the runtime weight-tier router
  controls. Omit it to keep the built-in runtime defaults; provide only the
  named tiers and fields you want to override. Canonical tier names are
  `trivial`, `light`, `medium`, `heavy`, and `reasoning`; unknown or
  case-mismatched names are rejected. Zero scalar tier values mean "preserve
  the runtime default" rather than "clear this constraint"; empty lists such as
  `prefer: []` or `requires: []` explicitly clear list fields. A
  `rlm.tiers.<weight>.model` value pins the candidate model for that tier, but
  the pinned candidate must still satisfy the tier's cost, provider, context,
  and capability constraints. Tier constraints guide model selection and
  capability filtering, but they are not provider attestations or verification
  of a worker's answer. When
  `max_cost_per_million` is positive, models with unknown, invalid, or
  unauthoritative pricing are excluded rather than treated as free; with no
  positive cap they may still be selected if no better known-priced candidate
  is available.

Cost handling is completion-first by default, regardless of the chosen model.
Set `per_review_budget_usd` to a positive amount only when a project
deliberately needs a cap. A caller can set `--budget <USD>` for one capped
review or `--no-budget` to bypass an existing configured per-review cap.

To cap by tokens instead, set `per_review_budget_tokens` (for example `2M:200k`, or
`{input: 2000000, output: 200000}`) or pass `-budget-tokens 2M:200k`. Buckley prices
the allowance for the review model's per-million-token rates and reports the result
on stderr. With `per_review_budget_usd` also set, the smaller dollar amount applies.
`-budget-tokens` cannot be combined with `--no-budget`, and a model with no known
price is an error.

When a per-review cap is set, it grows with the size of the review:
`budget = per_review_budget_usd + budget_per_kloc_usd * (changed lines / 1000)`,
clamped to `max_review_budget_usd` when that is above zero. Changed lines come
from the prioritized diff, so generated, minified and binary files (including
files matched by `generated_globs` or marked `linguist-generated` or `-diff` in
`.gitattributes`) add nothing. With `per_review_budget_usd: 0` a review stays
uncapped, and a base cap above the ceiling is kept. A configured token allowance
is a base cap and scales the same way. `--budget`, `-budget-tokens` and `--no-budget`
are never rescaled.

### Verification evidence

Buckbot does not run your tests. It reads proof that you ran them: verification
receipts bound to the reviewed tree, and CI checks on the reviewed head.

```yaml
review:
  verification:
    declared:                      # path globs -> the command and CI checks that cover them
      - name: js
        paths: ["client/**"]
        command: ["make", "test-js"]
        ci_checks: ["js-tests", "js-tests-b"]
      - name: go
        paths: ["**/*.go", "go.mod", "go.sum"]
        command: ["go", "test", "-p", "4", "./..."]
buckbot:
  verification:
    require: none                  # none | receipt | receipt-or-ci
    execute: false                 # let the review run verification in its sandbox (not recommended)
```

- **Receipts.** `buckley verify run` runs the declared commands in your real
  work tree and records a receipt for each; `buckley verify record -- <command>`
  wraps a run you are doing anyway. Both refuse a dirty tree. A receipt holds
  the repository, commit, tree hash, command, directory, exit status, start and
  duration, a digest of the combined log (the log is kept in the evidence
  store, in `ledger.db`), and the environment (OS, architecture, Go and Node
  versions, hostname). A review accepts a receipt only if its tree hash equals
  the reviewed head's tree and its log still matches the digest. Receipts are
  not signed (Buckley has no signing facility); the tree hash and digest guard
  against accidental reuse, not against someone who edits the ledger.
- **Retention.** Verification receipts and their logs expire after the durable
  evidence retention period (180 days by default). Explicit user and retained-run
  pins preserve both. Verification recording honors `resources.storage_bytes`
  (512 MiB by default) and reclaims expired receipts and orphan logs before writing.
- **Reruns.** When several receipts on a tree share the same command,
  directory and path globs, the newest one counts. A passing rerun replaces an
  earlier failure of the same command on that tree.
- **CI.** For a PR, check runs reported on the exact head commit count.
  `ci_checks` names the checks that cover a declared glob; a pending, failed,
  skipped or other-commit check does not cover it. Duplicate named checks
  must all pass. With no `ci_checks` mapping declared, the default is lenient:
  CI on the reviewed head counts for every changed path once every reported check
  has completed and none failed (skipped checks are fine, and at least one must
  pass). A failing check blocks and is named; a pending or queued check keeps the
  paths unverified and the gate says CI is not finished. Declare `ci_checks` for
  per-path precision, or record a verification receipt.
- **Report.** Every review ends with a "Verification Evidence" section listing
  covered paths with the receipt or check that covers them, failing evidence
  (a finding: a review does not approve over it), and unverified paths. A
  review with unverified paths still completes; its verification line reads
  "unverified".
- **Requiring evidence.** With `require: receipt` or `receipt-or-ci`, Buckbot
  checks coverage before any model call or snapshot work. Missing coverage exits
  with status 16 and lists the uncovered paths and the `buckley verify record`
  commands that would cover them; failing evidence exits with status 17. No
  tokens are spent. Documentation-only paths need no evidence.
- **Precedence.** `--require-verification=<mode>` flag, then the PR label, then
  `./.buckley/config.yaml`, then the user config, then `none`. The report names
  the source. Labels: `buckbot:verify-required` (receipt-or-ci),
  `buckbot:verify-receipt`, `buckbot:verify-optional` (none); with several, the
  strictest wins (`receipt` is stricter than `receipt-or-ci`). `buckley pr --require-verification` (or `--require-receipt`,
  `--no-require-verification`) sets the label when it creates or updates a PR,
  creating the label in the repository if it is missing, and removes only the
  other `buckbot:verify-*` labels. `buckley pr label <pr>` with the same flags
  sets the label on an existing PR without regenerating its title or body.
- **Running verification in the review (not recommended).** `--run-verification`
  or `buckbot.verification.execute: true` restores the old behavior: the review
  runs build and test commands in its offline sandbox and may fail validation
  when they cannot run. With that on, the limit below applies.

Host verification (the test and build runs Buckbot does before the model, only
with `--run-verification`) runs under its own limit: `--evidence-timeout` or
`host_evidence_timeout_seconds`. By default it may use half of the time left,
and the model always keeps at least a quarter, so a slow test suite cannot
starve the review.
Reviews also have no per-review tool-call cap by default. Set
`buckbot.max_tool_calls` to a positive value for an explicit cap, such as when
experimenting with an expensive model, or pass `--max-tool-calls N` for one
run. Zero keeps the cap off; normal timeouts, verification limits, and the
runaway-loop governor still apply. Repository-wide reviews additionally receive
a complete tracked-file inventory plus a Canopy structural TOC containing major
call sites, important-flow caller/callee edges, complexity hotspots, and
parse/call-graph health. They are expected to maintain a `COMPLETE`/`PARTIAL`
coverage ledger. They default to a 20-minute
outer timeout; pass `--timeout` when a larger repository needs more time.

### providers

API provider configuration.

```yaml
providers:
  openrouter:
    enabled: true
    api_key: ""  # Use env var instead: OPENROUTER_API_KEY
    base_url: https://openrouter.ai/api/v1
    # Keep these models on the provider that holds your own key (BYOK).
    byok_providers:
      openai/: openai

  openai:
    enabled: false
    api_key: ""  # OPENAI_API_KEY
    base_url: https://api.openai.com/v1

  anthropic:
    enabled: false
    api_key: ""  # ANTHROPIC_API_KEY
    base_url: https://api.anthropic.com/v1

  google:
    enabled: false
    api_key: ""  # GOOGLE_API_KEY
    base_url: https://generativelanguage.googleapis.com/v1beta

  # Route models by prefix to specific providers
  model_routing:
    openai/: openai
    anthropic/: anthropic
    google/: google
    gpt-: openai
    claude-: anthropic
    gemini-: google
```

`providers.openrouter.byok_providers` maps a model-ID prefix (or an exact model
ID) to an OpenRouter provider slug. If you added your own provider key to
OpenRouter ("bring your own key", BYOK), OpenRouter can still send a request to
another endpoint for the same model, and that endpoint bills OpenRouter credits
instead of your key. A matching request is sent with `provider.only` set to the
slug, so it stays on your key. The longest matching prefix wins. Buckley skips
the pin when the request already sets `provider.only` or `provider.order`, or
when a fallback chain mixes models with different pins.

This matters most with `buckbot.openrouter_privacy_fallback`. For `openai/*`
models, OpenRouter's zero-data-retention endpoints are Azure only, so a ZDR
request never reaches an OpenAI BYOK key. With the pin, the ZDR attempt gets
OpenRouter's policy 404 and the fallback retries with
`provider.data_collection: deny` on the pinned provider. If you need strict
ZDR instead, leave the model unpinned and fund OpenRouter credits.

When OpenRouter rejects a request with HTTP 402 and its routing metadata says
`is_byok: false`, Buckley's error names the credit-billed route and this
setting.

**Security Note:** Never commit API keys in config files. Use environment variables or `~/.buckley/config.env`.

### prompt_cache

Provider prompt caching controls.

```yaml
prompt_cache:
  enabled: true
  providers: [openrouter, openai_compatible, openai]
  system_messages: 2
  tail_messages: 8
  key: "project-cache-key"
  retention: "24h" # in-memory | 24h | 5m | 1h
```

**Selection & behavior:**
- Caching is on by default for `anthropic`, `openrouter` and `openai`.
  Generic `openai_compatible` and `litellm` endpoints opt in through
  `providers`, because some reject `cache_control` content parts.
- If `providers` is empty, caching applies to any provider that supports it.
- `openrouter` and `openai_compatible` mark the last text part of the first
  `system_messages` system messages and the last `tail_messages` turns with
  `cache_control`, never more than four marks per request.
- `openai` uses `prompt_cache_key` and `prompt_cache_retention` (no message trimming).
- `openai` on GPT-5.6 and later also gets an explicit breakpoint after one-shot
  `--context-file` text, and a derived `prompt_cache_key` when `key` is unset.
- Native Anthropic caching puts a breakpoint on the system prompt and after
  one-shot `--context-file` text, plus automatic caching for the conversation
  tail on Claude 5 models. `retention: 1h` (or `24h`) selects the 1-hour cache
  lifetime for those breakpoints; anything else uses 5 minutes.
- `openrouter` puts `cache_control` after one-shot `--context-file` content.
  Claude models (`anthropic/...`) also get one on the system prompt and the
  `retention: 1h` lifetime; Gemini models get a single plain breakpoint,
  because OpenRouter uses only the last one for Gemini. Cache prices come from
  OpenRouter's model list (`input_cache_read`, `input_cache_write`); a write
  price below the input price is Gemini's storage charge and is added to the
  input price.
- `buckley -p --context-file` turns caching on for that run even when
  `enabled` is false.
- A `--budget` run can use caching when the model has cache-read and
  cache-write prices: the built-in Claude 5 entries carry them, and
  `providers.<name>.pricing` sets them for other models. The cap prices cache
  reads and writes; input whose cache state the provider does not report is
  charged at the write price, except on OpenRouter, whose reported charge is
  the invoice. Without cache prices a budgeted run is sent uncached, with a
  warning naming the missing key.

```yaml
providers:
  openai:
    pricing:
      gpt-6.2-astra:
        input_per_million: 8.0
        output_per_million: 40.0
        cache_read_per_million: 0.40
        cache_write_per_million: 10.0
        # cache_write_1h_per_million: Anthropic 1-hour writes, for retention 1h
```
- Per-request `prompt_cache` settings override config defaults.

### diagnostics

Debugging and logging controls.

```yaml
diagnostics:
  # Log provider metadata and up to 10,000 bytes of each consumed body under BUCKLEY_LOG_DIR (default: .buckley/logs/network.jsonl).
  # The file resets at 8 MiB; older diagnostics are discarded. Response bodies are logged on EOF/close; SSE bodies are omitted.
  # WARNING: This can capture prompts and code; keep disabled unless debugging.
  network_logs_enabled: false
```

**Environment overrides:**
- `BUCKLEY_NETWORK_LOGS_ENABLED=true` - Enable network request/response logging
- `BUCKLEY_DISABLE_NETWORK_LOGS=true` - Force-disable network request/response logging

### encoding

Serialization preferences.

```yaml
encoding:
  use_toon: true  # Use TOON format (saves ~30% tokens)
```

TOON is a compact serialization format. Set `false` for standard JSON when integrating with external tools.

**Environment overrides:**
- `BUCKLEY_USE_TOON=false` - Disable TOON
- `BUCKLEY_DISABLE_TOON=true` - Disable TOON

### orchestrator

Feature workflow orchestration settings.

```yaml
orchestrator:
  # Trust level for autonomous operations
  trust_level: balanced  # conservative | balanced | autonomous

  # Auto-retry failed operations
  max_self_heal_attempts: 3

  # Maximum review iterations before requiring approval
  max_review_cycles: 3

  # Automatically start workflow on feature request
  auto_workflow: false

  # Planning mode settings
  planning:
    enabled: true
    complexity_threshold: 0.6  # Score above triggers planning
    planning_model: ""         # Use execution model if empty

    # Long-run autonomous mode
    long_run_enabled: false
    long_run_max_minutes: 30
    long_run_log_decisions: true
    long_run_pause_on_risk: true
```

**Trust Levels:**

| Level | Behavior |
|-------|----------|
| `conservative` | Pause for approval on most operations |
| `balanced` | Auto-approve safe operations, pause on risky |
| `autonomous` | Minimal interruptions, high trust |

### approval

Permission and safety settings.

```yaml
approval:
  # Approval mode
  mode: safe  # ask | safe | auto | yolo

  # Additional paths with write access (beyond workspace)
  trusted_paths: []

  # Paths never writable (even in yolo mode)
  denied_paths:
    - ~/.ssh
    - ~/.gnupg
    - ~/.aws
    - /etc
    - /var

  # Allow network access without prompting (in auto mode)
  allow_network: false

  # Tools that can run without approval (in ask mode)
  allowed_tools:
    - read_file
    - list_files
    - search_files
    - semantic_search

  # Tools that always require approval (even in yolo mode)
  denied_tools: []

  # Shell command patterns that auto-approve
  auto_approve_patterns:
    - go test
    - go build
    - npm test
    - make test
    - pytest
```

**Approval Modes:**

| Mode | Description |
|------|-------------|
| `ask` | Explicit approval for all writes and commands |
| `safe` | Read anything, write workspace only, shell needs approval |
| `auto` | Full workspace access, approval for external operations |
| `yolo` | Full autonomy (dangerous, use with caution) |

### permissions

Glob rules for tool calls, and one switch for agent launches. The switch,
`allow_agent_harness`, is operator-only: put it in `~/.buckley/config.yaml` or in
a file you pass with `--config`. Buckley ignores it in a repository's
`.buckley/config.yaml`, and no environment variable sets it.

```yaml
permissions:
  # Let the model start other agent CLIs from run_shell. Operator-only.
  allow_agent_harness: false

  # Glob rules. A deny in any list wins.
  project:
    - tool: run_shell
      arg_pattern: "*docker*"
      action: ask
  user: []
```

`project` and `user` hold the rules. Each rule has a `tool` (`*` matches every
tool), an `arg_pattern` (a glob on the command or path), an `action` (`allow`,
`ask`, `park` or `deny`) and, optionally, a `command_class`. Unlike
`allow_agent_harness`, a repository's `.buckley/config.yaml` can set these lists.
As elsewhere, a list in a later file replaces the earlier list whole.

`allow_agent_harness` controls a built-in deny. By default, `run_shell` refuses a
command that starts `buckley`, `codex`, `claude`, `opencode`, `aider`,
`cursor-agent`, `gemini`, `amp` or `copilot`, also behind `env`, `sudo`,
`timeout`, `nohup`, `nice`, `exec` and `command`. No allow rule lifts this deny,
and it holds in every approval mode. `goose` is not on the list, because two
tools use that name: the database migration tool and Block's agent CLI. A `goose`
command runs whether the key is off or on.

Set the key to `true` to remove that deny. The TUI, ACP, one-shot runs, the
headless and IPC runners, the gRPC ACP server, and the `goal`, `plan`, `execute`,
`execute-task` and `experiment` commands then let the model run `buckley commit`,
`buckley pr`, `codex exec` and the like. `buckley review` and `buckley review-pr`
do not read the key.

With the key on:

- These `buckley` commands stay denied: `buckley trust allow`, `deny` and
  `reset`, and their aliases `trust`, `restrict`, `forget` and `rm`;
  `buckley goal approve`, with or without `--deny`; `buckley remote tokens create`
  and `buckley remote tokens revoke`; and `buckley remote login`. They change a
  project's trust decision, resolve a parked approval, mint or revoke an API
  token, and store remote credentials. The key opens agent launches, not
  self-escalation. Before the key existed, Buckley denied every `buckley`
  command, so these are denied as they were. Buckley reads the line the way the
  shell does. Startup flags such as `--config` between the words of a command do
  not hide it, and neither does an empty or quoted value for a flag, a `$(...)`
  that gives one word, a line continuation, a redirection or a comment.
- Buckley also denies a `buckley` command whose subcommand or verb it cannot
  read, such as `buckley $CMD allow .`, `buckley goal "$ACTION" run-1` or
  `buckley trust "$VERB" .`. A flag spelled with an expansion before those
  words, such as `-c$(:)`, counts too, because it may become `-c` and take the
  next word as its value. The read-only forms run: `buckley trust status`,
  `buckley goal status` and `buckley remote tokens list`.
- Your own rules still apply. A rule with `command_class: agent_harness` in
  `permissions.project`, `permissions.user` or a posture still denies or asks.
- Another agent runs under its own rules, not Buckley's. The key does not stop
  these changes made through it: a launched agent can run `buckley trust allow`
  or `buckley goal approve` itself, for example through `codex exec "..."`. A
  nested `buckley` reads the config and trust store it finds when it starts, and
  the model can point it at others with `--config`, `HOME=` or
  `BUCKLEY_DATA_DIR=`. Buckley does not limit how deeply launched agents nest:
  the delegation depth guard covers the `invoke_*` tools, not `run_shell`.
- The check reads the command text and does not run the shell, so it is a guard
  rail, not a sandbox. It does not see through `sh -c`, `eval`, scripts, shell
  functions, `{ ...; }` groups, or `while` and `until` conditions. It does not
  know every wrapper or wrapper option: `xargs`, `setsid`, `time`, `env -S` and
  `sudo -r` slip past it, and so does a `+=` assignment before the program. It
  cannot read a program name that a variable, a glob or a substitution builds,
  and it does not know a copy of an agent binary under another name. It does not
  read a command inside backquotes or a substitution in double quotes, such as
  `echo "$(buckley goal approve run-1)"`, or the commands after a here-document
  whose text holds an unpaired quote, backquote or `${`. It cannot tell when a flag's
  value takes no word or several, as an unquoted `$VAR`, `$(...)` or `{a,b}` can:
  `buckley -c $VAR` runs `goal approve` when `VAR` holds
  `x.yaml goal approve run-1`, and `buckley -c $VAR x goal approve run-1` does
  when `VAR` is empty.
- A shell command can also edit `~/.buckley/project-trust.json` or
  `~/.buckley/config.yaml`, including setting this key for later sessions;
  `approval.mode` has the same exposure. To contain a model, use the sandbox
  settings.

### tools.read_roots

Let read-only file tools read paths outside the working directory. Each entry is
a directory or a single file; there are no default roots.

```yaml
tools:
  read_roots:
    - ~/.hyphae/spaces/m31labs-bon-voyage   # a whole Hyphae space
    - ~/specs/architecture.md               # or exactly one file
```

User and project (`.buckley/config.yaml`) lists are combined. `buckley --read-root PATH`
(repeatable) adds roots for one run. `~` and environment variables are expanded, and a
root that does not exist is an error. Unset or empty environment variables and
non-regular files (such as devices or named pipes) are rejected. `read_file`, `list_directory`, `find_files`,
`search_text`, `file_exists` and `code_outline` can read inside a root. Write, edit,
delete, move and shell tools do not inherit read roots; their existing permissions
and sandbox policies still apply. Explicit `approval.denied_paths` and
`sandbox.denied_paths` take precedence over read roots, including resolved symlink
targets and entries returned by listings and searches. A symlink that leaves a root is refused. Inside a root these files are never read, listed or searched: `*.key`,
`*.pem`, `.env*`, `id_*`, `credentials*`, anything under `.catalog/identities/`, and
files that neither group nor others can read (such as mode 0600). Read roots work at
every trust level because they are read-only. A one-shot run prints them as `read roots
(read-only):` next to `workdir:`.

### resources

Set resource budgets in user config; project config cannot change them.

```yaml
resources:
  session_memory_bytes: 8388608 # 8 MiB of retained working state per session
  storage_bytes: 2147483648     # 2 GiB per database; evidence blobs count at their stored size
  undo_storage_bytes: 134217728 # 128 MiB per live TUI session's private undo cache
  undo_capture_bytes: 536870912 # 512 MiB of raw file and pathname bytes per snapshot
```

Headless and TUI session memory accounting bounds retained conversation history
and queued input; the TUI shares its allocation with rendered history and undo
records. Resume loads
the original instructions, task, latest summary and a recent message window.
Older transcript records stay on disk for resume and replay. Trimming a window
starts a new provider continuation epoch. Instructions or a latest message that
cannot fit pause the session; raise the limit and restart to reload them.
This bounds retained working state, not total process RSS, provider-native state
or temporary allocations during a model or tool call. The minimum enabled memory
budget is 64 KiB; an explicit `0` disables it.

The TUI expires its oldest undo records to keep each live session's private Git
cache within `undo_storage_bytes` after a turn settles. The cache includes private
metadata and unique retained objects, counted by allocated file blocks on Unix
and 4 KiB rounded file sizes elsewhere. If one turn's before/after snapshots
cannot fit, completed files and transcript remain saved while undo history is
cleared. This does not delete resume or replay evidence. The minimum enabled undo
budget is 1 MiB; `0` disables this limit. Snapshot capture and Git ref updates need
temporary disk space beyond the retained budget. Cleanup failures are reported
and prevent further snapshot capture until cleanup succeeds.

Before staging or checking a worktree for undo/redo, `undo_capture_bytes` checks
eligible file sizes and pathname bytes without reading their contents. An
oversized input skips that turn's undo capture, reports the limit, and releases
unfinished snapshots while preserving completed work and published history.
Ignored files and paths outside the working scope do not count. This is an input
preflight: filters, file metadata and concurrent file growth can use additional
disk space. It is not a filesystem quota. The minimum enabled input limit is
1 MiB; `0` disables it. Restart to apply a changed limit to existing sessions.

On platforms with file locking, new undo caches keep an owner lease across the
UI process and its Git subprocesses. Opening another undo store reclaims marked
caches whose last owner has exited, including interrupted temporary indexes.
Live and paused sessions keep their snapshots. Older unmarked caches, markers
from another operating system, and caches with unexpected files or links are
preserved rather than guessed to be abandoned. Cleanup leaves durable transcript
and replay evidence intact.

Disk accounting is transactional. SQLite allocation, indexes and WAL growth also
have limits; conservative headroom can stop writes before the configured byte
total is reached. A full budget rejects further storage writes without deleting
active history or replay evidence. Work admission and tool effects reserve room
for their outcomes; a full budget pauses work. Raise the limit and restart, or
clean completed history before continuing.
Existing files above a newly lowered limit remain readable and are not truncated.
Workspace files, Git objects, external tool allocations and legacy shared blobs
are outside the database's owned budget.
The minimum enabled budget is 16 MiB; an explicit `0` disables it.

### retention

Completed history is cleaned at startup and every six hours. Active and paused
sessions, unfinished work, user pins and evidence referenced by retained runs
are protected. A run and its transcript expire together, preserving resume and
replay for retained history. These protections can exceed the count limits;
the storage budget then prevents further growth.

```yaml
retention:
  enabled: true
  interval: 6h
  history_ttl: 720h
  max_completed_sessions: 100
  max_completed_runs: 1000
  ephemeral_evidence_ttl: 720h
  durable_evidence_ttl: 4320h
  pressure_age: 336h            # prune older completed runs early past 80% of storage_bytes
```

Set retention in user config. A zero TTL or count disables that rule. Preview
cleanup with `buckley db cleanup --dry-run`, then run `buckley db cleanup` to
apply it. Use `--db path` for one database, or `--vacuum` to reclaim free space
in a legacy database; full vacuum needs temporary disk space. When a store passes
80% of `resources.storage_bytes`, `buckley verify` prunes completed runs and
unreferenced evidence older than `pressure_age` before recording, and retries once
if the budget still blocks the write. A zero `pressure_age` turns this off.

### memory

Conversation memory and compaction.

```yaml
memory:
  # Trigger compaction at this context usage percentage
  auto_compact_threshold: 0.9

  # Maximum compactions per session (0 = unlimited)
  max_compactions: 0

  # Enable semantic retrieval from past conversations
  retrieval_enabled: true
  retrieval_limit: 5
  retrieval_max_tokens: 1200

  # Discover a locally installed Hyphae space whose name matches the workspace.
  # Set this only when the workspace and space use different names.
  hyphae_recall: true
  hyphae_space: ""
```

When `hyphae_recall` is enabled, Buckley checks locally installed spaces with
`hypha spaces list` when a TUI, one-shot, or ACP session begins. A unique space
whose final URI segment matches the active workspace directory is made available
to the agent as durable project knowledge. `hyphae_space` pins a specific
installed space when that name-based match is unsuitable. Missing Hyphae or no
matching space is silently treated as no extra context; Buckley never invents a
space or writes to one directly.

### cost_management

Budget tracking and limits.

```yaml
cost_management:
  session_budget: 10.00   # Per-session limit in USD
  daily_budget: 20.00     # Daily limit
  monthly_budget: 200.00  # Monthly limit
  auto_stop_at: 50.00     # Pause when remaining budget hits this
```

When a budget is exceeded, Buckley pauses and asks for confirmation before continuing.

### git_clone

Controls which git clone URLs are allowed when Buckley needs to clone a repository (headless sessions, batch workers).

```yaml
git_clone:
  # Empty list means "allow all".
  allowed_schemes: [https, ssh]

  # Optional host allow/deny lists (supports exact hosts, suffixes like ".example.com", and wildcards like "*.example.com")
  allowed_hosts: []
  denied_hosts: []

  # When true and allowed_hosts is empty, reject loopback/private/link-local IPs (and hostnames that resolve to them).
  deny_private_networks: false
  resolve_dns: true
  dns_resolve_timeout_seconds: 2

  # scp-style git URLs like git@github.com:org/repo.git
  deny_scp_syntax: false
```

**Environment overrides:**
- `BUCKLEY_GIT_ALLOWED_SCHEMES`
- `BUCKLEY_GIT_ALLOWED_HOSTS`
- `BUCKLEY_GIT_DENIED_HOSTS`
- `BUCKLEY_GIT_DENY_PRIVATE_NETWORKS`
- `BUCKLEY_GIT_RESOLVE_DNS`
- `BUCKLEY_GIT_DENY_SCP_SYNTAX`
- `BUCKLEY_GIT_DNS_TIMEOUT_SECONDS`

### ipc

HTTP/WebSocket server for desktop UI and remote access.

`enable_browser: true` serves the embedded GoSX Mission Control UI. Set
`--assets <dir>` to explicitly override it with an external static directory;
the default `buckley` binary does not require a browser build tag or a separate
JavaScript toolchain.

```yaml
ipc:
  enabled: false
  bind: 127.0.0.1:4488
  enable_browser: false

  # CORS allowed origins
  allowed_origins:
    - http://localhost
    - http://127.0.0.1

  # Observability
  public_metrics: false # Expose /metrics without auth (healthz is always public)

  # Authentication
  require_token: false
  basic_auth_enabled: false
  basic_auth_username: ""
  basic_auth_password: ""

  # Web push (for notifications)
  push_subject: ""  # mailto: or https: URL
```

**Security:** When binding to non-localhost addresses, authentication is required.

### mcp

Model Context Protocol (MCP) server integration.

```yaml
mcp:
  enabled: true
  servers:
    - name: filesystem
      command: /path/to/mcp-server
      args: ["--stdio"]
      env:
        MCP_LOG_LEVEL: info
      timeout: 30s
      disabled: false
```

Each server command is launched as a subprocess and must speak MCP JSON-RPC over stdio.

### acp

Zed Agent Communication Protocol (ACP) gRPC server.

```yaml
acp:
  event_store: sqlite  # sqlite | nats
  listen: ""           # Empty = disabled, e.g., "127.0.0.1:50051"
  allow_insecure_local: false

  # TLS configuration (required for non-localhost)
  tls_cert_file: ""
  tls_key_file: ""
  tls_client_ca_file: ""

  # NATS configuration (when event_store: nats)
  nats:
    url: nats://127.0.0.1:4222
    username: ""
    password: ""
    token: ""
    tls: false
    stream_prefix: acp
    snapshot_bucket: acp_snapshots
    connect_timeout: 5s
    request_timeout: 5s
```

### worktrees

Git worktree management.

```yaml
worktrees:
  use_containers: false
  root_path: "" # optional; blank keeps operations scoped to the current repo
  container_service: dev
```

### batch

Kubernetes batch execution for CI/CD.

The Kubernetes client (`pkg/orchestrator/batch_coordinator.go`) is gated
behind the `batch_k8s` build tag, so the default `buckley` binary does not
carry the `k8s.io/client-go` dependency tree. Build with `make build-batch`
(or `go build -tags batch_k8s`) to get batch support. A default build with
`batch.enabled: true` fails with a clear "built without batch support" error.

```yaml
batch:
  enabled: false
  namespace: ""
  kubeconfig: ""
  wait_for_completion: true
  follow_logs: true

  job_template:
    image: ""
    image_pull_policy: IfNotPresent
    service_account: ""
    command: [buckley]
    args:
      - execute-task
      - --plan
      - "{{PLAN_ID}}"
      - --task
      - "{{TASK_ID}}"
      - --remote-branch
      - "{{REMOTE_BRANCH}}"
      - --remote-name
      - "{{REMOTE_NAME}}"
    env:
      BUCKLEY_PLAIN_MODE: "1"
    env_from_secrets: []
    env_from_configmaps: []
    config_map: ""
    config_map_mount_path: "/home/buckley/.buckley/config.yaml"

    # Workspace volume selection
    workspace_claim: ""
    workspace_mount_path: /workspace
    workspace_volume_template:
      storage_class: ""
      access_modes: [ReadWriteOnce]
      size: 20Gi

    # Shared config volume (recommended for hosted mode)
    shared_config_claim: ""
    shared_config_mount_path: /buckley/shared

    image_pull_secrets: []
    resources: {}
    node_selector: {}
    tolerations: []
    affinity: {}

    ttl_seconds_after_finished: 600
    backoff_limit: 1

  remote_branch:
    enabled: true
    prefix: automation/
    remote_name: origin
```

`buckley execute-task` expects to run inside a git repository. In Kubernetes jobs, set `job_template.env.BUCKLEY_TASK_WORKDIR` (default `/workspace`) and either mount a repo at that path or set `BUCKLEY_REPO_URL` so the worker can clone into the workspace volume before executing.

### retry_policy

Retry behavior for transient errors.

```yaml
retry_policy:
  max_retries: 3
  initial_backoff: 1s
  max_backoff: 30s
  multiplier: 2.0
```

### artifacts

File locations for plans, execution logs, and archives.

```yaml
artifacts:
  planning_dir: docs/plans
  execution_dir: docs/execution
  review_dir: docs/reviews
  archive_dir: docs/archive
  archive_by_month: true
  auto_archive_on_pr_merge: true
```

### workflow

Workflow behavior settings.

```yaml
workflow:
  planning_questions_min: 5
  planning_questions_max: 10
  incremental_approval: true
  pause_on_business_ambiguity: true
  pause_on_architectural_conflict: true
  pause_on_complexity_explosion: true
  pause_on_environment_mismatch: true
  review_iterations_max: 5
  allow_nits_in_approval: true
  generate_opportunistic_improvements: true

  task_phase_loop: [builder, verify, review]
  task_phases:
    - stage: builder
      name: Builder
      description: Generate and apply code changes
      targets: [Translate plan into code, Run tools/commands]
    - stage: verify
      name: Verifier
      description: Validate results locally
      targets: [Run tests/linters, Check edge cases]
    - stage: review
      name: Reviewer
      description: Review and enforce quality
      targets: [Catch regressions, Ensure conventions]
```

### compaction

Conversation compaction settings.

```yaml
compaction:
  context_threshold: 0.80
  task_interval: 20
  token_threshold: 15000
  target_reduction: 0.70
  preserve_commands: true
  models:
    - qwen/qwen3.6-flash
```

### ui

User interface preferences.

```yaml
ui:
  activity_panel_default: collapsed  # collapsed | expanded
  diff_viewer_default: collapsed
  tool_grouping_window_seconds: 30
  show_tool_costs: true
  show_intent_statements: true

  # Accessibility
  high_contrast: false
  use_text_labels: false
  reduce_animation: false
```

### personality

AI personality settings.

```yaml
personality:
  enabled: true
  quirk_probability: 0.15
  tone: friendly  # professional | friendly | quirky
  default_persona: ""
  phase_overrides: {}
```

### commenting

Code commenting requirements.

```yaml
commenting:
  require_function_docs: true
  require_block_comments_over_lines: 10
  comment_non_obvious_only: true
```

### git_events

Git webhook and automation settings.

```yaml
git_events:
  enabled: false
  secret: ""  # Webhook secret for validation
  auto_regression_plan: false
  webhook_bind: ":8085"
  regression_command: "./scripts/test.sh"
  release_command: "./deploy/push-image.sh"
  failure_command: "./notify/regression_failed.sh"
```

### input

Multimodal input processing.

```yaml
input:
  transcription:
    provider: api  # api | system | hybrid
    whisper_model: whisper-1
    api_endpoint: ""
    timeout: 60

  video:
    enabled: false
    max_frames: 5
    extract_audio: true
    ffmpeg_path: ""
```

### scratch

CorkScrewDB-backed local scratchpad and repository gotcha memory. Enabled by default unless disabled via YAML or environment overrides.

```yaml
scratch:
  enabled: true
  path: ""           # Custom scratch database path (defaults inside workspace/data dir)
  max_entries: 0     # Optional entry retention limit (0 = default)
  embedder: ""       # Embedder identifier override (or BUCKLEY_SCRATCH_EMBEDDER)
  embedder_dim: 0    # Vector dimension override (0 = embedder default)
  models_dir: ""     # Local embedding models directory (or BUCKLEY_SCRATCH_MODELS_DIR)
```

### embeddings

Local/hybrid embedding settings for semantic recall and code search. Enabled by default unless disabled via YAML or environment overrides.

```yaml
embeddings:
  enabled: true
  model: ""          # Embedding model override (or BUCKLEY_EMBEDDINGS_MODEL)
  dim: 0             # Vector dimension override (0 = model default)
  models_dir: ""     # Local embedding models directory (or BUCKLEY_EMBEDDINGS_MODELS_DIR)
```

## Environment Variables Reference

### API Keys

| Variable | Description |
|----------|-------------|
| `OPENROUTER_API_KEY` | OpenRouter API key |
| `OPENAI_API_KEY` | OpenAI API key |
| `ANTHROPIC_API_KEY` | Anthropic API key. Buckley also reads it from `~/.buckley/config.env` when YAML and the process environment supply no key. |
| `GOOGLE_API_KEY` or `GEMINI_API_KEY` | Gemini API key |

### Model Overrides

| Variable | Description |
|----------|-------------|
| `BUCKLEY_MODEL_PLANNING` | Override planning model |
| `BUCKLEY_MODEL_EXECUTION` | Override execution model |
| `BUCKLEY_MODEL_REVIEW` | Override review model |
| `BUCKLEY_MODEL_COMMIT` | Override commit generation model |
| `BUCKLEY_MODEL_PR` | Override PR generation model |

### Behavior

| Variable | Description |
|----------|-------------|
| `BUCKLEY_TRUST_LEVEL` | Trust level override |
| `BUCKLEY_APPROVAL_MODE` | Approval mode override |
| `BUCKLEY_USE_TOON` | Enable TOON encoding |
| `BUCKLEY_DISABLE_TOON` | Disable TOON encoding |
| `BUCKLEY_QUIET` | Suppress non-essential output |
| `BUCKLEY_SANDBOX` | Container mode (container/host/off) |

### Paths

| Variable | Description |
|----------|-------------|
| `BUCKLEY_DB_PATH` | Override primary SQLite DB path |
| `BUCKLEY_DATA_DIR` | Directory containing Buckley DB files |
| `BUCKLEY_LOG_DIR` | Override log directory (default: `.buckley/logs`) |
| `BUCKLEY_ACP_EVENTS_DB_PATH` | Override ACP SQLite event store path |
| `BUCKLEY_REMOTE_AUTH_PATH` | Override `remote-auth.json` path |
| `BUCKLEY_CHECKPOINTS_DIR` | Override checkpoints directory |

### IPC/Authentication

| Variable | Description |
|----------|-------------|
| `BUCKLEY_IPC_TOKEN` | IPC authentication token |
| `BUCKLEY_IPC_TOKEN_FILE` | Load IPC token from a file (used by `buckley serve`) |
| `BUCKLEY_GENERATE_IPC_TOKEN` | Generate + persist IPC token when missing (used by `buckley serve`) |
| `BUCKLEY_PRINT_GENERATED_IPC_TOKEN` | Print generated IPC token to stderr (used by `buckley serve`) |
| `BUCKLEY_BASIC_AUTH_ENABLED` | Enable basic auth |
| `BUCKLEY_BASIC_AUTH_USER` | Basic auth username |
| `BUCKLEY_BASIC_AUTH_PASSWORD` | Basic auth password |
| `BUCKLEY_PUBLIC_METRICS` | Expose /metrics without authentication |
| `BUCKLEY_PUSH_SUBJECT` | Web push subject |

### Prompts

| Variable | Description |
|----------|-------------|
| `BUCKLEY_PROMPT_COMMIT` | Custom commit prompt template |
| `BUCKLEY_PROMPT_PR` | Custom PR prompt template |
| `BUCKLEY_PR_BASE` | PR base branch override |

### Git

| Variable | Description |
|----------|-------------|
| `BUCKLEY_REMOTE_BRANCH` | Default remote branch |
| `BUCKLEY_REMOTE_NAME` | Default remote name |

### Display

| Variable | Description |
|----------|-------------|
| `NO_COLOR` | Disable colored output |

### Scratch, Embeddings & Swarm

| Variable | Description |
|----------|-------------|
| `BUCKLEY_SCRATCH` | Set `0`/`false`/`no`/`off` to disable scratchpad memory |
| `BUCKLEY_SCRATCH_DISABLED` | Set `1`/`true`/`yes`/`on` to disable scratchpad memory |
| `BUCKLEY_SCRATCH_EMBEDDER` | Override scratchpad embedder (`scratch.embedder`) |
| `BUCKLEY_SCRATCH_MODELS_DIR` | Override scratchpad models directory (`scratch.models_dir`) |
| `BUCKLEY_SCRATCH_GRPC_ADDR` | Override gRPC scratch server address exposed to swarm workers |
| `BUCKLEY_EMBEDDINGS` | Set `0`/`false`/`no`/`off` to disable local embeddings |
| `BUCKLEY_EMBEDDINGS_DISABLED` | Set `1`/`true`/`yes`/`on` to disable local embeddings |
| `BUCKLEY_EMBEDDINGS_MODEL` | Override embeddings model (`embeddings.model`) |
| `BUCKLEY_EMBEDDINGS_MODELS_DIR` | Override embeddings models directory (`embeddings.models_dir`) |
| `BUCKLEY_SWARM_CONTROL_DIR` | Override live swarm control socket and snapshot directory |

## Validation

Run `buckley config check` to validate your configuration:

```bash
$ buckley config check
Checking Buckley configuration...

Configuration files:
  ✓ User config:    /home/user/.buckley/config.yaml
  - Project config: .buckley/config.yaml (not found)

API keys:
  ✓ OpenRouter: configured (sk-or-v1...)
  - OpenAI: not set
  - Anthropic: not set
  - Google: not set

Dependencies:
  ✓ git: installed

✓ Configuration is valid
```

## See Also

- [CLI Reference](CLI.md)
- [Troubleshooting](troubleshooting.md)
- [Running Durable Goals](goals.md)
