# Buckley CLI Reference

Complete command-line interface documentation for Buckley.

## Synopsis

```bash
buckley [FLAGS] [COMMAND] [ARGS...]
```

## Global Flags

| Flag | Short | Description |
|------|-------|-------------|
| `--help` | `-h` | Show help message and exit |
| `--version` | `-v` | Show version, commit, and build information |
| `--config <path>` | `-c` | Use a custom configuration file |
| `--quiet` | `-q` | Suppress non-essential output (banners, tips) |
| `--no-color` | | Disable colored output (also respects `NO_COLOR` env) |
| `--tui` | | Force rich TUI interface (default when interactive) |
| `--plain` | | Read piped stdin as a non-interactive one-shot prompt (default when stdin is not a TTY; interactive TTY sessions without `-p` still launch the TUI) |
| `--model <id>` | `-m` | Override the model for the chat or one-shot session (for example `codex/gpt-6-luna`) |
| `--effort <level>` | | Set reasoning effort for chat or one-shot input (`auto`, `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`) |
| `--agent <path>` | | Load a `buckley.agent/v1` runtime profile for the session |
| `--task-intent <intent>` | | One-shot completion contract: `unknown`, `read_only`, or `mutation` (`-p` or piped input only) |
| `--tools <names>` | | Limit one-shot model tools (comma-separated, repeatable; approval rules and required protocol tools still apply) |
| `--encoding <format>` | | Set serialization format: `json` or `toon` |
| `--json` | | Shortcut for `--encoding json` |
| `--code-mode` | | Offer audited, isolated `exec_program` for batched repository analysis |
| `-p <prompt>` | | Run a single prompt and exit (one-shot mode) |

## Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success |
| `1` | General error (runtime failure, invalid input) |
| `2` | Configuration error (missing API key, invalid config) |

## Commands

### Interactive Session

```bash
buckley                    # Start interactive TUI
buckley -m codex/gpt-6.2-sol   # Start TUI with a specific model override
buckley -p "your prompt"   # One-shot mode: run prompt and exit
```

**One-shot mode** (`-p`) executes a single prompt, prints the response, and exits. Passing `--plain` (or piping stdin without a TTY) reads stdin and runs it through the same one-shot path; interactive TTY sessions without `-p` launch the TUI rather than a separate plain-scrollback REPL.

```bash
# Generate a commit message
buckley -p "Generate a commit message for the staged changes" --quiet

# Pipe input for one-shot execution
echo "Explain this error" | buckley --plain

# Require code changes and verification with restricted tools
buckley --task-intent mutation --tools read_file,edit_file,run_tests -p "Fix the failing parser test"
```

### Focused one-shot tasks

Choose the task contract explicitly and provide a small source list. For a spec or
plan returned on stdout, use `--task-intent read_only` and restrict tools to file
inspection. Give the required sections, target length, acceptance criteria, and
exact files in the prompt. Approved external sources need `--read-root` (repeatable)
or `tools.read_roots`; requesting a path in prose does not grant access.

```bash
buckley --task-intent read_only \
  --tools read_file,search_text,find_files \
  --read-root ~/specs/architecture.md \
  -p "Read AGENTS.md and ~/specs/architecture.md. Return a 700-word implementation plan with acceptance criteria. Distinguish existing behavior from proposals. Do not edit files." \
  > plan.md
```

To ask about a large document, pass it with `--context-file PATH` (repeatable).
Buckley puts the files before the question in the order given and marks them as a
cached prefix, so a second question about the same files reads the provider's
prompt cache instead of paying for the files again:

```bash
buckley -m anthropic/claude-fable-5-2 --context-file spec.md -p "Is the grammar ambiguous?"
buckley -m anthropic/claude-fable-5-2 --context-file spec.md -p "Which rules need lookahead?"
```

A context file can also be a PNG, JPEG or WebP image, found by its extension or its
bytes, of at most 3.75 MB. Each image goes to the model as an image in the same
cached prefix, in the order given:

```bash
buckley -m openai/gpt-6.2-astra --context-file title.png --context-file menu.png \
  -p "Critique the hierarchy of each screen in one line."
```

A spend cap (`--budget`) does not admit image input, because Buckley cannot count
image tokens before the request.

Unless quiet mode is on, every one-shot prints a `Usage detail:` line on stderr with input, output, cache-read
and cache-write tokens and the estimated cost, capped or not. It also says who pays:
`billed_to=anthropic` or `billed_to=openai` for a direct call, `billed_to=openrouter` with
OpenRouter's reported `provider_cost_usd`, or, for a bring-your-own-key call through
OpenRouter, `billed_to=openai(byok)` with the upstream provider's charge and OpenRouter's
fee shown apart. Select an OpenRouter route with the `openrouter/` prefix, for example
`-m openrouter/google/gemini-4-neon`.

One-shot runs have no tool-call, elapsed-time, output-token or cost cap unless you
ask for one. Read-only intent keeps its no-edit contract and instruction but adds no
limit, so a model that reads widely and thinks for a long time can finish. Set caps
for one run with `--max-tool-calls N`, `--max-elapsed DURATION` (for example `90m`),
`--max-output-tokens N` and `--budget USD`, or set them for every run with
`oneshot.max_tool_calls`, `oneshot.max_elapsed`, `oneshot.max_output_tokens` and
`oneshot.budget_usd`. Zero means no cap, and a flag overrides the config key. A run
that reaches a cap says which one and how to raise it. Repeated identical tool calls
and action cycles are still stopped: that detector guards against a loop that makes no
progress and is not a budget. `buckley agent run` also accepts `--max-tool-calls`,
`--max-elapsed-seconds`, `--max-output-tokens`, `--max-model-requests` and
`--budget` with an agent spec. Use `--dry-run --json` to inspect the invocation.
Output tokens include any provider reasoning allowance.

One-shot runs have no approver, so by default they are not offered `run_shell` or other
destructive tools. A trusted project can opt in to shell for a mutation run by naming
`run_shell` in `--tools`, passing `--allow-shell`, or setting `oneshot.allow_shell` to
true in config. Shell is granted only with `--task-intent mutation` in a project marked
trusted. The sandbox and approval rules and `approval.denied_tools` still apply to every
command. When `run_shell` is explicitly requested through `--tools` or `--allow-shell`
for a mutation run and shell is unavailable, the command exits before any model call and
prints the reason. If only the configuration requests shell access or the run is
read-only, Buckley can continue without a shell.

For `buckley agent run --allow-shell`, include `run_shell` in the agent's tool
allowlist. The same trust, intent, sandbox, and approval checks apply.

For a code change, use `--task-intent mutation`, name the files or behavior to
change and the relevant checks, and request a final account of changes and test
results. Keep repository verification requirements active. For committing already
prepared code, use the dedicated staged-diff helper instead of asking a general
agent to rediscover the repository:

```bash
git diff --cached --check
git diff --cached
buckley commit --yes --min --push=false
```

Stage only intended changes first. The commit helper binds its message to the
staged diff and checks that the diff has not changed; it does not substitute for
the project's tests. Push separately when authorized. Scripts should check the
exit code as well as the output: an incomplete answer is a failed run, even if a
partial draft was printed. Keep stderr as the diagnostic trace and stdout as the
deliverable. Successful exit does not establish the factual quality of a spec.

### TUI chat shortcuts

| Shortcut | Action |
| --- | --- |
| `Enter` | Send the current prompt |
| `Shift+Enter` | Insert a newline without sending |
| `Ctrl+P` | Open the command palette |
| `Ctrl+F` | Search conversation transcript |
| `Ctrl+B` / `Ctrl+Shift+B` | Toggle navigator / activity inspector panels |
| `Alt+M` / `Alt+R` | Cycle reasoning variant / recent models |
| `Alt+C` | Copy the latest code block |

Fenced code blocks use Tree-sitter syntax highlighting when Buckley has a
grammar for the declared language. Other code blocks remain readable with the
standard code style.

### plan

Generate a feature implementation plan.

```bash
buckley plan <feature-name> <description>
```

**Example:**
```bash
buckley plan user-auth "Add JWT-based authentication with refresh tokens"
```

**Output:** Creates a plan with tasks and implementation strategy, stored in the database.

### execute

Execute a previously created plan.

```bash
buckley execute <plan-id>
```

**Example:**
```bash
buckley execute 2024-01-15-user-auth
```

### execute-task

Execute a single task from a plan. Designed for CI/batch environments.

```bash
buckley execute-task --plan <plan-id> --task <task-id> [OPTIONS]
```

**Options:**
| Flag | Default | Description |
|------|---------|-------------|
| `--plan` | (required) | Plan identifier |
| `--task` | (required) | Task identifier |
| `--remote-branch` | `$BUCKLEY_REMOTE_BRANCH` | Branch to push after completion |
| `--remote-name` | `origin` | Git remote name |
| `--push` | `true` | Push to remote after completion |

**Example:**
```bash
buckley execute-task --plan user-auth --task implement-jwt --remote-branch feature/auth
```

### experiment

Run and inspect retained model comparison experiments.

```bash
buckley experiment run <name> -m <model> -p <prompt>
buckley experiment show <id|name> --format json > experiment.snapshot.json
buckley experiment compare --snapshot experiment.snapshot.json
```

`experiment show --format json` exports a versioned snapshot for one stored
experiment. The snapshot contains the experiment row, full stored run rows,
input manifests, observed model execution identity rows when available, public
run output, scalar metrics/status/errors, optional rich token-usage evidence,
cost-known/unknown markers, and retained criterion evaluation rows.
It does not embed worktree files or transcripts; `Run.Files` is only the stored
list of touched paths. Version 1 preserves the existing stored Go row shape for
nested experiment/run/evaluation fields, including capitalized field names such
as `ExperimentID` and `InputManifest`.

`experiment compare --snapshot <file>` reads that JSON file, validates the
bounded 16 MiB payload and checksum, and recomputes the comparison report
offline from retained rows only. It does not initialize providers, open the
Buckley database, dispatch tools, or re-run shell criteria. Its JSON output is
an envelope containing the source snapshot version, source snapshot digest, a
fixed local provenance disclaimer, and the recomputed comparison report.
Comparison cost ranking only uses runs with comparable authoritative cost
evidence. Legacy positive scalar costs remain usable, but legacy zero-cost rows
or retained usage marked missing, estimated, inconsistent, or otherwise
unpriceable are shown as unknown/known-subtotal evidence rather than as free
winners.

Privacy note: the snapshot intentionally preserves full public run output and
criteria details so future Buckley releases can re-evaluate stored comparison
logic. Treat it as sensitive if prompts, user code, command output, or error
text are sensitive. The snapshot checksum proves JSON self-consistency only; it
is not an execution attestation, the export is not an atomic database snapshot,
and the exporter version is not the historical harness identity that ran the
experiment.

### eval

Run project chat evaluation scenarios and inspect historical eval runs.

```bash
buckley eval list
buckley eval init
buckley eval run [scenario]
buckley eval runs
buckley eval show <run-id>
```

### goal

Record, execute, and inspect durable goals backed by the run ledger.

```bash
buckley goal start "<objective>"
buckley goal run <goal-id>
buckley goal status <goal-id>
buckley goal report <goal-id>
buckley goal list
```

### review

Review local repository changes against one immutable snapshot of the selected scope.

```bash
buckley review                            # review current worktree/branch changes
buckley review --scope worktree           # review uncommitted changes
buckley review --scope branch             # review branch diff against base
buckley review --project                  # advisory repository-wide assessment
buckley review --depth balanced           # map-then-falsify with verification
buckley review --model codex/auto         # route through Codex auto selector
```

Use `--include-untracked <path>` to explicitly include safe untracked files when needed. `--project` is advisory-only and cannot issue an approval verdict.

### commit

Generate and create a conventional commit from staged changes.

```bash
buckley commit [OPTIONS]
```

**Options:**
| Flag | Description |
|------|-------------|
| `--dry-run` | Show generated commit message without committing |
| `--yes` | Skip confirmation and create the commit |
| `--push=false` | Create the commit without pushing the current branch |
| `--paths <path>` | Commit only matching staged paths; repeatable |
| `--exclusive` | With `--paths`, reject staged files outside the selected paths |
| `-C <dir>` / `--dir <dir>` | Run as if started in `<dir>`, like `git -C`. The commit takes everything staged in that repository, so pair `-C` with `--paths` (and `--exclusive`) when another process may be staging there. Uppercase `-C`: lowercase `-c` selects the config file |
| `--context-trailer=false` | Omit the privacy-preserving change digest and aggregate stats trailers |
| `--allow-mixed` | Do not warn when generated files are staged next to source files |
| `--breaking <auto\|keep\|never>` | `BREAKING CHANGE` trailer policy (default `auto`). See [Breaking changes](#breaking-changes) |
| `--minimal-output` | Minimize terminal output |
| `--trace` | Show context audit and model reasoning after generation |
| `--model <id>` | Override the commit-message model |
| `--backend <api\|codex\|claude\|antigravity\|agy>` | Select the one-shot backend |
| `--effort <level>` | Override reasoning effort. No effect for a model that cannot reason and answer a required tool call in one request (`qwen/qwen3.8-flash` on OpenRouter); stderr then says so |
| `--timeout <duration>` | Time limit for generating the message, retries included. Default: `BUCKLEY_TIMEOUT_COMMIT`, then `BUCKLEY_ONESHOT_TIMEOUT`, then `5m` |
| `--squash <base>` | Squash every commit since the merge-base with `<base>` into one commit |
| `--force` | With `--squash`, allow squashing a protected branch (`main`/`master`) |
| `--force-with-lease` | With `--squash`, push the rewritten branch (`git push --force-with-lease`) |

Name files to stage after the flags: `buckley commit --yes -- main.go`. The flag
parser stops reading flags at the first file, so a flag written after one (for
example `buckley commit main.go -C /other`) is an error, not a dropped flag. A
`--` ends the flags, and a file name that starts with `-` goes after it.

**Environment Variables:**
- `BUCKLEY_MODEL_COMMIT` - Override model for commit generation
- `BUCKLEY_COMMIT_BACKEND` - Override backend; falls back to `BUCKLEY_ONESHOT_BACKEND`, then `api`
- `BUCKLEY_EFFORT_COMMIT` - Override effort; falls back to `BUCKLEY_ONESHOT_EFFORT`, then reasoning config
- `BUCKLEY_TIMEOUT_COMMIT` - Time limit for generation (a duration such as `90s` or `5m`); falls back to `BUCKLEY_ONESHOT_TIMEOUT`, then `5m`
- `BUCKLEY_PROMPT_COMMIT` - Override prompt template

**Example:**
```bash
git add -p                    # Stage changes
buckley commit                # Generate, confirm, create, and push
buckley commit --dry-run      # Preview commit message
buckley commit --yes --push=false  # Create without confirmation or push
```

Generated commits include `Buckley-Change-Hash` and `Buckley-Change-Stats`
trailers by default. The hash binds the message to the exact staged diff; the
stats record only aggregate file and line counts. No paths, filenames, or diff
content are stored in these trailers. Buckley rechecks the staged diff before
committing and aborts if it changed after message generation. Disable the
trailers with `--context-trailer=false`; the staged-diff recheck still runs.

#### Generated files

A commit of generated files only (build output, minified or vendored files,
files that `.gitattributes` marks `linguist-generated`) gets a fixed
`update(<scope>): regenerate ...` message without a model call. When generated
files are staged next to source files, `buckley commit` warns and names them,
because the message can then describe only the source change. Test data is not
counted: files under `testdata/` or `__snapshots__/` and `*.golden` or `*.snap`
files change with the code they test. `--allow-mixed` turns the warning off for
one commit.

#### Headers and bullets over the limit

A header of more than 72 characters goes back to the model once, with the limit
and the current length, so that it can write a shorter one. If the next answer
is still too long, `buckley commit` shortens it in this order: it removes
filler words and a trailing qualifier, then cuts words from the end of the
subject so that the subject ends on a content word (never on `from`, `to`,
`with` and similar words). It keeps the scope unless the subject would be left
with fewer than 4 words, and only then drops the scope. Each change is printed
on stderr.

A bullet of more than 20 words goes back to the model once, with the bullet
number and the limit, so that it can shorten its own words. If the next answer
is still too long, `buckley commit` cuts the bullet at a clause break or at the
word limit, and prints `buckley: changed the generated message: cut bullet N
from X to Y words` on stderr. Check that a cut bullet still says what changed.

#### Breaking changes

The model marks a commit as breaking, and must then say what users or importers
have to change; the message gets a `BREAKING CHANGE:` trailer with that reason.
`buckley commit` keeps that claim for any change to production code, also under
`internal/`, because such a change can still alter what a command does for the
people who run it. With `--breaking=auto` (the default) it drops the claim only
when every changed file is a test, a fixture (`testdata/`, golden files,
snapshots) or documentation, and prints a note on stderr. `--breaking=keep`
always keeps the claim the model makes; `--breaking=never` always leaves it out.
`buckley pr` takes the same flag and applies the same rule to its Breaking
Changes section.

#### Merge, cherry-pick, and revert commits

When `MERGE_HEAD`, `CHERRY_PICK_HEAD`, or `REVERT_HEAD` is present (a
conflict stopped the operation mid-way), `buckley commit` completes it
instead of creating a normal commit:

- **Merge**: refuses if any path is still unmerged, then generates a
  message with subject `merge(<scope>): Merge <source> into <target>` and a
  body that summarizes the incoming commits and states how each conflicted
  file was resolved (kept one side, or combined both). Buckley writes the
  header; the model supplies the scope and the body, and only those are
  checked. `buckley commit-check` accepts this header as it is and applies
  the bullet limits to the body.
- **Cherry-pick**: completes with the original commit's message plus a
  `(cherry picked from commit <sha>)` trailer. No model call is made — the
  message is already known.
- **Revert**: completes with git's default `Revert "<subject>"` / `This
  reverts commit <sha>.` message. No model call is made.
- **Rebase**: `buckley commit` refuses and prints guidance to run `git
  rebase --continue` after resolving conflicts. Buckley does not drive
  interactive rebases.

A prepared `git merge --squash` message (`SQUASH_MSG`, no `MERGE_HEAD`) is
used as extra context for a normal generated commit message.

#### Squashing commits

```bash
buckley commit --squash main            # squash topic's commits onto main's merge-base
buckley commit --squash main --push=false
buckley commit --squash main --force-with-lease   # push the rewritten branch
```

`--squash <base>` soft-resets the current branch to its merge-base with
`<base>`, then creates one commit with a generated message summarizing the
whole range (subject plus a body listing the key changes). Safety:

- refuses if the working tree has uncommitted tracked changes;
- refuses to squash a protected branch (`main`/`master`) unless `--force`;
- prints the pre-squash `HEAD`, recoverable from the reflog (`git reset
  --hard <printed sha>`);
- never force-pushes: squashing rewrites history, so pushing the result
  needs the explicit `--force-with-lease` flag. Without it, the commit is
  created locally and left unpushed.

### pr

Generate and create a GitHub pull request.

```bash
buckley pr [OPTIONS]
```

**Options:**
| Flag | Description |
|------|-------------|
| `--dry-run` | Show generated PR without creating |
| `--output <file>` | Also write the title and body to `<file>`, in the form `--body-file` reads. With `--dry-run` this saves the text for review |
| `--body-file <file>` | Post `<file>` without a model call. A first line `Title: ...` is the title; the rest is the body. Spaces, tabs and line breaks at both ends of the body are trimmed and CRLF becomes LF; nothing else changes (a Unicode space such as U+00A0 is content and stays). By default, the body must retain the template headings and checklist items; extra author sections and checklist items are allowed |
| `--title <text>` | Use this title instead of the generated one or the one in `--body-file` |
| `--breaking <auto\|keep\|never>` | Breaking Changes section policy (default `auto`), the same rule as for `buckley commit`. See [Breaking changes](#breaking-changes) |
| `--yes` | Skip the confirmation prompt |
| `--head <branch>` | Branch the PR comes from (default: the checked-out branch). `owner:branch` names a fork's branch; `owner` must own the repository of the push remote (`BUCKLEY_REMOTE_NAME`, default `origin`) |
| `--base` | Base branch. Default: `BUCKLEY_PR_BASE`; else the remote's default branch (`refs/remotes/<remote>/HEAD`, which `git remote set-head <remote> --auto` refreshes); else `main`, `master` or `develop` on the remote, then the same names locally. An error when none exists |
| `-C <dir>` / `--dir <dir>` | Run as if started in `<dir>`, like `git -C`. Relative `--context-file`, `--config` and `--agent` (`BUCKLEY_AGENT`) paths resolve against the directory you launched in, so a file in the target repository cannot stand in for them. Uppercase `-C`: lowercase `-c` selects the config file |
| `--push=false` | Do not push the head branch before creating the PR |
| `--draft` | Create the PR as a draft |
| `--no-update` | Fail instead of replacing the title and body of an open PR for the head |
| `--diff-budget <bytes>` | Byte budget for the diff in the prompt (default 300000) |
| `--require-verification` / `--require-receipt` / `--no-require-verification` | Set the Buckbot verification label on the PR |
| `--verbose` | Show the context audit and the model's reasoning |
| `--cost=false` | Do not print the token and cost lines |
| `--context-file <path>` | Author notes for the PR; repeatable, oldest first. See [Author notes](#author-notes) |
| `--template=false` | Skip repository template enforcement for `--body-file`, or keep Buckley's own generated sections. See [Pull request template](#pull-request-template) |
| `--strict` | Fail, and create nothing, when the generated text states a decision or a number that has no source (a command that has no source only warns), when the body is out of the pull request template's shape, or when an author checkbox line or section has no place. Default: warn. See [Checks against the sources](#checks-against-the-sources) |
| `--model <id>` | Override the PR model |
| `--backend <api\|codex\|claude\|antigravity\|agy>` | Select the one-shot backend |
| `--effort <level>` | Override reasoning effort. No effect for a model that cannot reason and answer a required tool call in one request (`qwen/qwen3.8-flash` on OpenRouter); stderr then says so |
| `--timeout <duration>` | Time limit for generating the text, retries included. Default: `BUCKLEY_TIMEOUT_PR`, then `BUCKLEY_ONESHOT_TIMEOUT`, then `5m` |

**Environment Variables:**
- `BUCKLEY_MODEL_PR` - Override model for PR generation
- `BUCKLEY_PR_BACKEND` - Override backend; falls back to `BUCKLEY_ONESHOT_BACKEND`, then `api`
- `BUCKLEY_EFFORT_PR` - Override effort; falls back to `BUCKLEY_ONESHOT_EFFORT`, then reasoning config
- `BUCKLEY_TIMEOUT_PR` - Time limit for generation; falls back to `BUCKLEY_ONESHOT_TIMEOUT`, then `5m`. `pr merge` uses it too
- `BUCKLEY_PROMPT_PR` - Override prompt template
- `BUCKLEY_PR_BASE` - Base branch when `--base` is not given
- `BUCKLEY_REMOTE_NAME` - Remote for fetches and pushes (default `origin`)

**Example:**
```bash
buckley pr                    # Create PR for current branch
buckley pr --dry-run          # Preview PR title and body
buckley pr --base develop     # Target specific base branch
buckley pr --head feature -C ~/work/repo --yes   # PR for a branch another process has checked out
```

#### Review the text, then post that text

Each run asks the model again, so the text of a dry run is not the text a later
run would post. To post what you read:

```bash
buckley pr --dry-run --output pr.md --context-file pr-notes.md   # 1. write the text
$EDITOR pr.md                                                     # 2. read it, change it
buckley pr --yes --body-file pr.md                                # 3. post that file
```

`--output` writes `Title: <title>`, a blank line and the body. `--body-file`
reads the same form and makes no model call, so it needs no provider key; the
head and base checks, the push and the open-PR lookup run as usual. `--title`
replaces the title in either mode. `--body-file` cannot be combined with
`--context-file`. Under `-C`, both paths resolve against the directory you
launched in.

#### Output for scripts

When standard output is a terminal, `buckley pr` shows a progress spinner, a
header, a preview box and the text. When it is a file or a pipe, standard output
holds the text once, as `--output` writes it, and then, after a real run, the
PR's URL on a line of its own:

```text
Title: add(api): retry budget

## Summary
...
https://github.com/owner/repo/pull/12
```

Progress, the model line, warnings and the cost go to stderr, each as one plain
line: no spinner frames, no cursor escapes, no box. So `buckley pr --dry-run >
pr.md` writes a file that `--body-file pr.md` posts.

#### Pull request template

When the repository has a pull request template, the body follows it. Buckley
reads `.github/PULL_REQUEST_TEMPLATE.md`, `PULL_REQUEST_TEMPLATE.md` or
`docs/PULL_REQUEST_TEMPLATE.md` (also in lower case) from the base branch, where
GitHub reads it, and from the head branch when the base has none. An uncommitted
template is not read. `--template=false` keeps Buckley's own sections.
A template whose first non-blank line starts with a space or a tab (blank lines
before it are fine) is refused before the model is called, with a message that
says so: a body is trimmed at its start in places (see `--body-file`), and
that would remove the indentation of the line and could change how its block
is read. Start the template with a heading, a comment or a paragraph at column 0.

Buckley reads the Markdown of the template, of the notes and of the model's text
with Markdown++ (`m31labs.dev/mdpp`), the organisation's CommonMark-based parser,
through one reader. Markdown++ selects the structural nodes (headings, checkbox items, code blocks, comments in the template and
in model text), not line scans. The adapter around it also validates the syntax of a heading's source range, identifies the fence style of a code block, locates the check mark in a task item, and inspects the text of the HTML that the parser hands over (comment delimiters, heading tags). Three things stay textual by design: the short-label
rule that splits a notes file into sections (a label is a property of a line of the notes, as it always was),
the removal of HTML comments from a notes file when it is read, which searches the text so that it fails
closed (see [Author notes](#author-notes)), and the one form test of a setext underline (a line of only `=` or only `-`,
up to three leading spaces) in the guard described under "Known limits of the reader". Structure follows Markdown++'s reading, which is CommonMark in the cases below (the exceptions are listed under "Known limits of the reader"): a `#`
line inside a fenced or indented code block, an HTML block or a comment is text;
a setext heading is a paragraph of one or more lines over a line of only `=` or
only `-`; a list or a block quote is not part of a setext heading. Every line
ending (LF, CRLF or a lone CR) is turned into LF when a template, a notes file or
a model field enters Buckley, before anything reads it, and the body is written
with LF.

The body keeps the template's shape:

1. **Headings.** For a template with at least one section that is not a pure
   checklist, the top-level headings of the body (ATX or setext, at the
   template's levels) are the template's top-level headings, in its order. This
   holds whether the template has sections that ask for text or only fixed text
   and checkboxes. Buckley adds nothing after the template as a new top-level
   section. A Testing, Counters, Evidence, Not verified or Known gaps section of
   the notes that no template section takes, the Not verified statement, the
   breaking-change statement, the related issues, and (for a template with no
   section that asks for text) Buckley's own Summary, Changes, Testing and
   Review Focus are written as subsections one level below the template's
   deepest heading, at the end of one template section. Every top-level heading
   of the text placed there moves down so that the highest sits below the
   template's deepest heading, keeping the relative nesting: an ATX heading
   changes its `#` markers in place, and a setext heading becomes one ATX line
   (its lines joined by single spaces; the underline goes). A heading that the
   parser reads inside a code block, an HTML block, a comment, a list item or a
   block quote is not a heading of the body and is left as it is. At heading
   level 6 the label is bold text. Among the Markdown headings of a notes file,
   only ATX headings delimit notes sections; short labels can also start
   sections, and a setext heading inside a carried section stays in it.

   After rendering, `buckley pr` reads the body with the same parser and
   compares its top-level headings at the template's levels with the
   template's, read the same way, and its checkbox lines with the template's
   (see "Checkboxes" below). An extra or a missing heading, and a changed,
   missing, extra, moved or reordered checkbox line, is a warning that names
   it, and an error with `--strict`. This catches text that changes
   how the parser reads what follows it: an unclosed code fence or an unclosed
   `<pre>` block in the notes or in the model's text swallows the template
   headings after it, and the check reports them as missing. If the template
   itself has an HTML block that swallows a heading, the parser reads that
   heading as text in the template and in the body alike.

   GitHub renders the body to HTML, and raw HTML can change what is seen although
   the Markdown tree does not show it, so three more rules apply (with a
   template): (a) in every field of the model's text, a closed HTML comment is
   removed (also inside another HTML block), and a comment opener with no closer
   in the same field and a raw heading element (`<h1>` to `<h6>`, with
   attributes) that the parser hands over as raw HTML are written as text by
   escaping the opening `<` as `&lt;`; one warning names the field and the
   construct. An upper-case tag that the parser reads as a Markdown++ component
   (such as `<H2 class="x">` after prose) is not raw HTML to the parser and is not
   escaped: it is a blocking warning (see the first item under "Known limits of
   the reader"). A line that GitHub may render as a setext underline although the
   parser shows a paragraph is made text by a backslash before its first
   character (the same warning, and also under "Known limits"). (b) The author's text is not
   rewritten: an unclosed comment opener in a carried notes section, or a raw
   heading element at or above the template's deepest level, is a warning that
   names the section and the line, and an error with `--strict`. (c) The check of
   the fully assembled body, in every layout (Buckley's own sections included),
   reports a comment opener with no closer and a raw heading element at or above
   the template's level, in HTML that the parser hands over as raw HTML (so not
   in a code block); the body may have no more of them than the template has.
   For a template with a place for text it also reads the assembled body again
   and compares its top-level headings with the template's (the same headings,
   in order, and no other at the template's levels), whatever happened to the
   text on the way.
   It also compares the checkbox lines of the body with the template's and
   blocks a setext-underline hazard (see "Known limits").
   Notes files cannot carry a comment opener without a closer at all: reading the
   file refuses it.

   Known limits of the reader. Markdown++ is a superset of GitHub's Markdown, and
   version 0.5.0 reads some inputs differently from GitHub. Until `buckley pr` can
   ask for GitHub's reading, these are guarded without a second parser:
   - A construct that only Markdown++ has is a blocking shape warning that names
     the construct and the line ("Markdown++ reads this differently from
     GitHub"), an error with `--strict`, when it is in the model's text or in the
     final body (the template may have as many as it has itself); in the author's
     notes it is a warning. The node types treated this way: component (an
     upper-case tag such as `<H2 class="x">` after prose), expression (`{name}`),
     container directive (`:::note`), admonition (`> [!NOTE]`), front matter,
     definition list, table of contents, embed, diagram, slide and math block.
     This guard goes away when the reader can ask mdpp for GitHub's reading.
   - A parse error, a recovery diagnostic of the parser (a block kept as text, a
     budget hit) or a source range that cannot be used means the structure cannot
     be certified. A template like that stops generation with an error that names
     it (`--template=false` is the way out); for the body it is a blocking
     warning. A notes file that cannot be split exactly is carried whole under
     the heading `Notes from <file>`, as written, with a non-blocking warning
     that names it; this holds with and without a template, and without a
     template it is the one place where a note that selects no section reaches
     the body. The layout without a template is otherwise as before, except
     that the notes' headings come from the parser (a heading-looking line
     inside an HTML block no longer splits a section; an empty ATX heading can
     end one), every line ending in a model field or a notes file is read
     as LF, and a blank line is a line of only spaces and tabs (a line of only
     U+00A0 is text), which also decides the label rule and the blank lines
     trimmed at the edges of a carried section. The fixed Not verified statement names no tool (see [Author notes](#author-notes)).
   - Markdown++ 0.5.0 does not read a multi-line setext heading when the
     document begins with an HTML block (a template that starts with a comment)
     or a thematic break: it reports a paragraph where GitHub renders a heading.
     Until Buckley requires a Markdown++ release that reads it, a guard applies. It
     depends on the parser's paragraph classification and source ranges; only
     the test for the form of an underline (only `=` or only `-`, up to three
     leading spaces, optional trailing spaces) is independent of them. A line with
     that form, directly below a line that is not blank, is a hazard when the
     parser reports that line above as part of a paragraph at the top level of
     the text or in no block at all, and does not report the underline as part of
     a heading. A blank line holds only spaces and tabs (CommonMark section 2.1);
     a line of only U+00A0 or another Unicode space is paragraph text, and the
     parser leaves it out of its block ranges, so it counts as a paragraph line.
     A code block, a table, front matter, a list item, a block quote, and a
     thematic break after a blank line, as Markdown++ recognizes them, are other
     nodes and never match. The guard can raise a false alarm where Markdown++
     misses an HTML block that interrupts a paragraph (`T`, then `<pre>`, then
     `=`); it then refuses a path that was safe, never the reverse. In the model's text the line is made text
     by a backslash before its first character (`=` becomes `\=`, `---` becomes
     `\---`), with a warning; CommonMark then reads a paragraph. In a carried
     notes section, in the final body and in the template, it is a blocking
     warning (for the template, generation stops).

   The section for a block is the first whose heading, guide comments or
   checkbox text has a word that starts with a keyword of the kind
   (case-insensitive):

   | Kind | Keywords |
   |------|----------|
   | Testing, Evidence | `test`, `validat`, `verif`, `correct` |
   | Counters | `counter`, `perf`, `benchmark` |
   | Not verified, Known gaps | `unvalidated`, `not verified`, `unverified`, `unsure`, `risk`, `limit`, `gap` |
   | Breaking changes | `break`, `compat` |
   | Related issues | `issue`, `relat`, `link` |

   When no section has a keyword (or the kind has none), the block goes to the
   end of the last template section that is not a pure checklist. Only when
   every section is a pure checklist does the block follow Buckley's own
   sections as a top-level section (the template stays last). Then
   `buckley pr` warns on stderr and names the notes section, and `--strict`
   makes that an error. The generated Not verified statement also warns in that
   case, but `--strict` does not fail on it, because only the author can fix an
   author section that has no place.
2. **Checkboxes.** An item is a task-list item as the parser reads it
   (`- [ ]`, `* [x]`, `+ [X]`, `1. [ ]`, also nested), in a section or before
   the first heading. A checkbox-shaped line in a code block, an HTML block or
   a comment is fixed text, because the parser does not read it as an item. An
   item's identity is the rest of its first line without HTML comments, white
   space collapsed; case matters. Every item is written in the template's order,
   byte for byte except its check mark, and the final check verifies it: the
   body's checkbox lines are the template's lines, in the same order, each under
   the same heading. After the one character inside the brackets (space, `x` or
   `X`) is masked, the two lines must be byte for byte equal, with the list
   marker, the indentation and any trailing spaces (two trailing spaces are a
   hard break, so they are content). The white space at the end of the body is trimmed, so the
   last line may lose its trailing white space. Whether a template line is the
   last line depends on where it ends up in the body, not on where it stands in
   the template: a template that ends with an item with trailing
   spaces keeps them when generated text follows the item. The checkbox lines of
   the author's notes may be added. A mismatch is a blocking warning that names
   the line. A line that the template hides behind a comment on the same line
   (`<!-- guide -->- [ ] A`) is not an item of the template; when the comment is
   removed from a section that received text, the line becomes an item, and the
   check blocks it. A comment that starts on the item's
   line stays with it, also when it spans lines; independent guide comments of
   a section that received text go. The check mark of every item comes from the
   notes: it is ticked when the notes contain a ticked item with the same
   identity in a section the template section takes, or in a notes section
   headed `Checklist`, and otherwise unticked. An item that the template has
   ticked (`[x]` or `[X]`) and the notes do not tick is cleared, with a warning
   that names it (`--strict` does not fail on it). A checkbox line in a section
   the template section takes that matches no item of that section is not
   written; stderr names it, and `--strict` makes that an error. The author's
   other lines in the section follow the checklist.
   A notes section headed `Checklist` counts only when a template is used (with
   `--template=false` or no template it is an ordinary section). It only ticks;
   its other text goes after the checklist of a template section with the same
   heading, else it is placed like a section of no known kind, or, when the
   template is only checklists, named in a warning (an error with `--strict`).
   In a template section without checkboxes, and in a placed section, the
   author's checkbox lines are the author's own list and are written as the
   author wrote them. The model's checkbox lines are dropped everywhere, with one
   warning that counts them: the model never ticks, adds or removes a checkbox.
3. **Fixed text.** The template's fixed text is written word for word, except
   that a blank line may be added or removed at the edge of a section, line
   endings are normalized to LF, and the end of the body is
   trimmed. The start of a body made from a template is not trimmed when it is
   generated, and at the end spaces, tabs and line breaks are trimmed. The first
   non-blank line of a template is at column 0 (see above), so trimming the
   start with the same set, as `--body-file` does, can only remove blank lines.
   One definition of edge white space applies to every trim of a body: spaces,
   tabs and line breaks. A Unicode space such as U+00A0 is content and is never
   trimmed from a body made from a template. Without a template, white space at
   both ends of the body is trimmed as before. The guide comments of a section that received text
   are left out; a section that received nothing stays as the template has it.
   (Removing a comment can change how the parser reads the lines around it; the
   final check reports a heading that appears this way.)
4. **Open sections.** A section that has only comments under its heading asks
   for text. A notes section whose heading equals the template heading fills it
   word for word (see [Author notes](#author-notes)); so does a section of the
   kind that the heading names. Otherwise the model writes one text for it,
   guided by the comments, and that text replaces them. A section the model
   leaves empty stays as the template has it. Text the model writes for a
   section that a notes section already fills is ignored.

A template in which every section is a pure checklist (or that has no headings)
follows Buckley's own sections; the author's ticks still apply to it.
`--template=false` ignores the template.

#### Author notes

`--context-file` gives the model notes that the diff cannot show: why the change
exists, what was run, what was measured. The model reads them as data, not as
instructions, and reads at most 16,000 bytes of them; `buckley pr` warns when it
cuts them.

A model rewrites what it reads, so the parts that must not change are copied by
code. A section of a notes file reaches the PR body word for word, under the
author's heading, when the heading names one of these (with a pull request
template, the exceptions are checkbox lines, which are reconciled with the
template's, and headings inside a placed section, which move down; see
[Pull request template](#pull-request-template)):

| Section | Headings that select it |
|---------|-------------------------|
| Testing | starts with `Testing`, `Tests`, `Test plan`, `Verification`, `Validation`, `How to verify` or `How to test` |
| Counters | contains the word `counters` |
| Evidence | contains the word `evidence` |
| Not verified | contains `not verified`, `unverified`, `not verify`, `not tested`, `untested`, `not measured`, `not validated` or `not checked` |
| Known gaps | contains `known gaps`, `known limitations` or `known issues`, or is `Gaps` or `Limitations` |

A section starts at an ATX heading (`## Evidence`) that the parser reads at the
top level (not one inside a code block, an HTML block, a list or a quote) and
ends at the next such heading of the same or a higher level. A short label on a line of its own
(`Evidence` above a list, or `Not verified:`) also starts one; it ends at the
next heading or the next such label. An author Testing section replaces the
testing steps the model writes. When no notes file has a Not verified section,
the body always says that the author stated nothing, also when the model wrote
text of its own for a Not verified slot of the template (that text follows the
statement). The statement is plain text that names no tool, vendor or model: it
says that the notes name nothing as unverified (or that there were no notes),
that the text is written from the notes, the commits and the diff, and that no
check was run to write it.

HTML comments (`<!-- ... -->`) in a notes file are never sent to the model and
never published. Buckley removes every comment when it reads the file, wherever
it is: in prose, in inline code and in a fenced code block. The model, the
carried sections and the sources that the text is checked against all see the
note without them. A `<!--` that has no closing `-->` is an error that names the
file and the line: close the comment, or write the opener another way (for
example `&lt;!--`) when it is meant as text. The same error applies when removing
a comment would join the characters around it into a new `<!--` (for example
`<!<!-- x -->--`): the text after it cannot be trusted, so the file is refused
instead of being cut. Comments are removed once, when the file is read. Other
text in a carried section is copied word for word (with a template, subject
to the checkbox and heading rules above).

When two files have a section of the same kind, the body carries both, in the
order of the files. A later file never replaces an earlier one, so remove a
stale section from its file. The prompt still tells the model that a later note
is the current one for the text it writes.

```bash
buckley pr --dry-run --context-file handoff.md --context-file pr-notes.md
```

#### Checks against the sources

The sources of a PR text are the author's notes, the commit messages, the diff,
the file list and `AGENTS.md`. After the model answers, `buckley pr` compares
what it wrote with them:

- **The command check is a warning.** For a testing step that names a command
  (a backtick span that starts with a program such as `go`, `make` or a script
  path, or a step that starts with such a program in plain text, with its
  arguments in code format when it has any: ``go test ./pkg -run `TestFoo` ``),
  `buckley pr` looks for the command in the sources, with inline code marks
  ignored on both sides. When it does not find it, stderr names the step and the
  command text it could not find. The step stays in the body as written, and
  `--strict` does not fail on this warning. The check reads prose with a
  heuristic: it takes the text up to a lone `-` or `--`, a dash, a colon before
  a space, a semicolon, a parenthesis, or a plain word that is not a flag, a
  path or a flag value (such as `1` in `-count 1`; a trailing sentence period
  does not make a flag value). A flag in a code span after prose is checked on
  its own. It can miss an unsourced command and can warn about a sourced one.
  An unformatted plain-word flag value such as `-tags integration` ends the
  command; later flags before an explicit prose separator may be checked
  separately. To get exact testing steps, put the
  commands you ran in a Testing section of a notes file: such a section is
  copied by code, word for word.
- A word that states a decision (`rejected`, `approved`, `decided`, `ruled out`,
  `agreed`, `abandoned`, `dismissed`, `declined`) gets a warning when neither the
  notes nor the commit messages use that word.
- A number of two or more digits gets a warning when it appears nowhere in the
  sources.

Code cannot rewrite a sentence, so these are warnings on stderr and the text
stays as the model wrote it. A command in the running text of a template
section is a command warning too. With `--strict` the decision and number
warnings are errors: nothing is pushed or created, and a dry run exits
non-zero. Command warnings never are.

The evidence that buckley gathers for the PR text comes from commits. The diff,
commit log, file list, `AGENTS.md` and `.gitattributes` are read from the head
branch's git objects, not from the working tree, so uncommitted edits and the
checked-out branch do not reach it. That covers what buckley collects. With
`--backend codex`, `--backend claude`, or `--backend antigravity` (`--backend agy`), the agent CLI runs in the directory
where buckley runs (the `-C` target, when given) and has read tools of its own,
so it can still read the checked-out branch and uncommitted files. Reading
`.gitattributes` from the head commit needs git 2.40 or newer; an older git makes
buckley warn and read the working tree's `.gitattributes` instead.
`$GIT_DIR/info/attributes` and `core.attributesFile` apply in both cases.

The checks that can fail without a model run before the model call:
confirmation (`--yes` or `--dry-run` when stdin is not a terminal), `gh`, the
head and base branches, at least one commit ahead, and conflicts with an open
PR.

`buckley pr` takes flags only. Name the branch with `--head`. The flag parser
stops reading flags at the first plain argument, so `buckley pr --yes feature -C /other`
is an error, not a PR for the directory you launched in.

How the head is read and pushed, with the worktree untouched in every case.
Fetching the remote branch skips `FETCH_HEAD` (git 2.29 or newer), so a `git pull`
that another process runs in the same checkout cannot pick up the fetched
branch:

| Head state | Evidence | Push |
|------------|----------|------|
| Local only | Local branch | Pushed (see `-u` below); an error before the model call with `--push=false` |
| Remote only | `<remote>/<branch>`, after fetching that one branch | None |
| Local equals remote | Local branch | Nothing to send, so no push and the branch config stays as it is. The one exception is the checked-out branch (no `--head`) when it does not track `<remote>/<branch>`: a push that sends nothing records the upstream |
| Local ahead | Local branch | Fast-forward (see `-u` below). With `--push=false`: `<remote>/<branch>`, with a warning, because the PR holds only what the remote has |
| Local behind | `<remote>/<branch>`, with a warning | None |
| Diverged | Refused | Never forced |

`-u` records an upstream. Without `--head`, `gh` finds the head through the
branch's upstream, so the push passes `-u` unless the branch already tracks
`<remote>/<branch>`. With `--head`, `gh` is told the head and another process may
have the branch checked out, so `-u` goes only to a branch that has no upstream.
An upstream that exists, even one that points elsewhere, is left alone.

Without `--head`, a detached `HEAD` is an error. The open-PR lookup is keyed on
the head branch and on the owner of the head repository (the push remote's
owner), because `gh` lists PRs by branch name only. Neither the PR for whichever
branch the worktree has checked out nor a PR from a same-named branch of
another repository is edited, and in a fork checkout your own PR is the one
found. An explicit `--base` that differs from the open PR's base is refused, not
retargeted; `--no-update` refuses any open PR for the head. Before an update
replaces the title and body of an open PR, `buckley pr` tries to save the text
it replaces under the git directory as `buckley/pr-<number>-<time>-<random>.md`
(the random part keeps two saves in one second apart) and stderr names the
file; `buckley pr --yes --template=false --body-file <that file>` puts it back even if the template has changed. When the copy
cannot be written, a warning says so and the update goes on without a copy. If `gh pr create`
prints no PR URL, `buckley pr` fails instead of labeling a PR it cannot name.

### pr merge

```bash
buckley pr merge <number> [--squash|--merge|--rebase] [--admin] [--delete-branch]
```

Generates a squash or merge commit title and body from the PR's commits,
diff, and description (plain language, conventional `action(scope): subject`
grammar), then merges it with `gh pr merge --subject/--body`. A `--rebase`
merge preserves each original commit message, so no message is generated
and `--subject`/`--body` are not passed.

**Options:**
| Flag | Description |
|------|-------------|
| `--squash` / `--merge` / `--rebase` | Merge method (default: the repository's preferred allowed method — squash, then merge, then rebase) |
| `--admin` | Use administrator privileges to bypass merge requirements. Never implied by any other flag. |
| `--delete-branch` | Delete the local and remote branch after merge |
| `--dry-run` | Print the generated title and body without merging |
| `--yes` | Skip confirmation and merge |
| `--model <id>` / `--backend <api\|codex\|claude\|antigravity\|agy>` / `--effort <level>` / `--timeout <duration>` | Same as `buckley pr` |

Before merging, buckley runs `gh pr checks <number>` and refuses, listing
every check that is not passing, when any required check is failing or
still pending. This check is unconditional: `--admin` bypasses GitHub's own
merge requirements, not buckley's own check-passing gate.

**Example:**
```bash
buckley pr merge 42 --squash --delete-branch
buckley pr merge 42 --dry-run   # preview the generated squash message
```

For `commit`, `pr`, and `pr merge`, reasoning effort follows this precedence:
`--effort` > `BUCKLEY_EFFORT_COMMIT` or `BUCKLEY_EFFORT_PR` >
`BUCKLEY_ONESHOT_EFFORT` > `models.reasoning`. Accepted flag and environment
values are `low`, `medium`, `high`, `xhigh`, and `max`; other values fail with
an error. Existing config values such as `auto` and `off` retain their meaning.

The `codex` backend passes effort as `-c model_reasoning_effort="<value>"` to
`codex exec`. Without `--model`, `BUCKLEY_MODEL_COMMIT`, or `BUCKLEY_MODEL_PR`,
it omits the model argument so the Codex CLI selects its configured default.
Utility model config applies to the `api` backend. The `claude` backend ignores
effort and logs a debug note. The `antigravity` backend (alias `agy`) invokes
`agy --input-format stream-json --output-format stream-json --json-schema <file> --disable-slash-commands`,
reads the prompt over stdin as a `user` stream event, forwards `--model` when
explicitly set and `--effort` (`low`, `medium`, `high`, `xhigh`, or `max`), and
honors `BUCKLEY_AGY_COMMAND` (falling back to `BUCKLEY_ANTIGRAVITY_COMMAND`, then
`agy`). API requests use the existing reasoning capability checks and
compatibility rules; choose an effort supported by the selected model.

```bash
buckley commit --backend codex --effort xhigh
buckley pr --backend codex --model gpt-6.1-sol --effort high
buckley commit --backend agy --model gemini-4-hydrogen-medium
```

Both `commit` and `pr` use the `api` one-shot backend by default (OpenRouter, or
another configured provider). By default (`oneshot.data_policy: none`, or
`BUCKLEY_ONESHOT_DATA_POLICY=none`), these requests carry no
`provider.zdr`/`provider.data_collection` field and are not subject to the
durable-goal model-data-policy contract — only the OpenRouter account's own
privacy/guardrail settings apply, the same as any other request. Set
`oneshot.data_policy: zdr` to force zero data retention (relaxing only for a
recognized OSS-licensed workspace) or `oneshot.data_policy: deny` to force
non-ZDR retention with `data_collection: deny`; both opt-ins require the
workspace to carry recognized OSS license evidence and fail closed otherwise.
This setting is independent of Buckbot's `openrouter_privacy_fallback`.

### buckbot

Buckbot is Buckley's general-purpose review agent. It uses the same governed
review runtime as `review` and `review-pr`, while making the review intent
explicit in scripts, CI, and team workflows.

Unless overridden with `--model` or `BUCKLEY_MODEL_REVIEW`, Buckbot uses
`deepseek/deepseek-v4-pro-0813` through OpenRouter. The account's privacy and
guardrail settings must allow a matching endpoint.

If the configured Buckbot policy is
`openrouter_privacy_fallback: zdr_then_data_collection_deny`, Buckley tries a
ZDR route first and retries one policy-filtered 404 with
`data_collection: deny`. This makes DeepSeek usable when it has no ZDR route,
but it is not equivalent to ZDR; leave the setting disabled for strict
zero-retention reviews.

```bash
buckley buckbot                         # review current local scope
buckley buckbot --scope branch          # review the current branch
buckley buckbot repo                    # advisory repository-wide assessment
buckley buckbot repo --depth balanced   # evidence map plus targeted falsification
buckley buckbot repo --depth in-depth   # exhaustive coverage and verification
buckley buckbot pr 123                  # review a GitHub PR without posting
buckley buckbot pr 123 --post           # explicitly post that PR review
buckley buckbot --max-tool-calls 12      # opt into an experimental tool cap
```

`buckley buckbot repo` is equivalent to `buckley review --project`. It is
repository-wide, advisory-only, and cannot issue an approval verdict. Posting
to GitHub is never implicit: it requires `--post` on a PR review.

Repository reviews start with a complete Git-visible tracked-file inventory,
plus a filtered immutable capture of safe non-ignored untracked text files in
project/worktree reviews. The map is a navigable table of contents:
it includes repository metrics, complexity hotspots, major call sites, and
direct caller/callee edges for important flows, along with call-graph and parse
health. The model must expand that map into a coverage ledger for every
tracked source, test, configuration, and documentation area. The model reads long files
in explicit pages. A report requires `COMPLETE` coverage. The CLI
writes usable unfinished text to stdout or to `--output`. It adds an
incomplete banner and exits nonzero. Partial text cannot authorize a
merge. Project reviews default to a 20-minute wall-clock window. Use
`--timeout 45m` for a larger repository. The
snapshot boundary excludes ignored paths, agent instructions, secret-like
paths/content, symlinks, binary/control content, and oversized files; excluded
paths are listed in the review rather than silently treated as inspected.

`review`, `review-pr`, and every `buckbot` alias accept
`--effort <level>`. Accepted levels are `low`, `medium`, `high`, `xhigh`, and
`max`. Precedence is `--effort` >
`BUCKLEY_EFFORT_REVIEW` > `BUCKLEY_ONESHOT_EFFORT` > `buckbot.reasoning`, with
`models.reasoning` and adaptive policy supplying existing defaults when
`buckbot.reasoning` is `auto`. Flag and environment overrides stay fixed across
review-size planning and adaptive model selection. Reviews select their backend
through the model's configured provider; use the `codex/` model prefix for Codex.

```bash
buckley review --model codex/gpt-6.1-sol --effort high
buckley review-pr 123 --model codex/gpt-6.1-sol --effort xhigh
buckley buckbot repo --model codex/gpt-6.1-sol --effort max
```

Every review surface supports three depth modes. `--depth spot` is the fast
health scan and is the default for compatibility. `--depth balanced` performs
a map-then-falsify pass and requires a model-directed verification attempt when
a repository gate exists. `--depth in-depth` removes generated turn/tool
ceilings (explicit operator caps still win), expands important call and state
paths, runs an adversarial pass, and requires a coverage plus verification
ledger. `--in-depth` is a shorthand for `--depth in-depth`; `standard`,
`detailed`, and `exhaustive` are accepted aliases for the corresponding modes.
No-test gates are typed as not applicable; required unavailable evidence fails
the pass instead of being silently counted as passing evidence.

Screenshots: `buckley review-pr 123 --image before.png --image after.png`
attaches up to five local PNG, JPEG or GIF files (10 MiB each, 20 MiB in total)
to the review as pixels. Buckley reads each file once, when the command starts,
and sends the same bytes with every model call of that review. A symlink, a
directory, a URL or a file that is not an image is refused. Text inside an
image and the captions are treated as data, not as instructions.
`--image` works only when the primary model and the critic model run on a provider
that carries the pixels. The Codex, native Anthropic, Google and Ollama providers
turn each message into text today, so Buckley refuses `--image` for them and
names the provider, instead of running a review that never saw the image. An
inline image is counted as a fixed 1,600 input tokens, an estimate, not by the
length of its file.

Verification: `buckley verify run|record|list` manage receipts, and
`buckley buckbot ... --require-verification=none|receipt|receipt-or-ci` sets
the evidence a review needs before it starts (exit 16 when missing, 17 when
failing, no tokens spent). See `docs/CONFIGURATION.md`, "Verification evidence".

A review that ends early prints `Stop reason: <kind>` and `Cause: <detail>` in its
"Incomplete review" banner and exits with a status for that kind: 10 budget
(the cause shows spent and limit), 11 timeout, 12 turn limit, 13 tool-call
limit, 14 provider error, 15 validation failure, 18 output limit, 1 unclassified. The salvaged
text is not a merge verdict. With `--run-verification`, `--evidence-timeout <duration>` caps the host
verification that runs before the model (default: half of the time left; the
model keeps at least a quarter). See `docs/CONFIGURATION.md` for
`buckbot.budget_per_kloc_usd`, `buckbot.max_review_budget_usd` and
`buckbot.generated_globs`.

Buckbot is uncapped by default: a model is allowed to finish its review rather
than being truncated by an automatic dollar ceiling. Use `--budget <USD>` only
when a run needs an explicit spending limit. If an older project configuration
sets `per_review_budget_usd`, use `--no-budget` for a completion-first review.
Reviews also have no default per-review tool-call cap. Use
`--max-tool-calls <N>` when experimenting with an expensive model and you want
an explicit inspection/verification ceiling. The monetary and tool-call caps
are independent. These caps work for local, repo and PR reviews.
`--max-output-tokens <N>` caps output tokens for each model request.
Reasoning tokens use that same per-request cap. `--max-model-requests <N>`
caps model requests for the whole review. Shards, repair work, and critic
calls all count toward that cap. `--budget-tokens 40k:8k` sets separate
shared input and output pools for the whole review. Buckbot creates those
pools directly only when the provider reports zero prices and supports
output limits. Ollama, OpenAI-compatible routes, LiteLLM, and free
OpenRouter routes can qualify. Paid routes convert the allowance to a
dollar cap. Unknown pricing rejects the requested allowance before
dispatch. Buckbot reserves a conservative input bound before each call
and settles it against provider usage when available. If a tool result
would crowd out the next call, Buckbot sends a shorter view and retains
the original execution evidence. The ordinary timeout, synthesis reserve,
verification, and governor safety controls still apply.

Child runs use an explicit execution contract. `step_cap`, `max_tool_calls`,
`max_model_requests`, `max_elapsed_seconds`, `max_cost_usd`, and
`timeout_seconds` can narrow an individual `spawn_subagent` request. Zero or an
omitted value means no contract-specific ceiling; repetition/cycle protection,
provider limits, cancellation, and operator emergency fuses still apply. When
action work stops after gathering evidence, Buckley reserves a final
tools-disabled synthesis request when the declared model-request and cost
ceilings still allow it. Model-request, tool, and elapsed ceilings are hard
harness limits. A cost ceiling is a conservative client-side admission limit,
not provider-side payment authorization: Buckley prices an explicit input and
output envelope before dispatch and rejects a response and all of its tool
calls if provider-reported usage crosses the remainder. Provider billing or
token accounting can still differ after a request has been accepted upstream.
The child is explicitly incomplete whenever Buckley cannot safely admit or use
the request.
Child stdout and stderr stream to a private 32 MiB spool; snapshots keep only a
256 KiB head/tail preview, while the retained transcript is pinned to evidence
before the spool is removed. A child that reaches the spool ceiling fails
explicitly with observed and retained byte counts.

For API models, Buckbot automatically exposes audited read-only code mode on
the immutable review snapshot when bubblewrap is working. This lets a model
compose repository-wide inventories and cross-file checks in one program
without network access or a mount of the live checkout. If the sandbox is
unavailable, Buckbot keeps the ordinary snapshot-rooted inspection tools. An
exact `--model` value remains exact in both cases.

### review

Review local changes with repository context.

```bash
buckley review                         # the worktree against the base branch
buckley review --scope branch          # commits only
buckley review --output review.md      # write the review to a file
buckley review > review.md             # the same through a redirect
```

| Flag | Description |
|------|-------------|
| `--scope <worktree\|branch\|changes>` | What to review (default `worktree`) |
| `--base <branch>` | Base branch to compare against |
| `--model <id>` / `--effort <level>` | Review model and reasoning effort (`BUCKLEY_MODEL_REVIEW`, `BUCKLEY_EFFORT_REVIEW`) |
| `--depth <spot\|balanced\|in-depth>` | Review depth (default `spot`) |
| `--output <file>` | Write the review to a file instead of standard output |
| `--no-interactive` | Never show the fix menu |
| `--timeout <duration>` | Total time limit |

After the review, a menu offers to let the model fix findings. The menu reads
answers from standard input, so it appears only when standard input and
standard output are both terminals. A script or an agent gets the review and
no menu, without `--no-interactive`. When standard output is a file or a pipe,
it holds the review text alone; the model line, the attempt counts and the cost
go to stderr.

### review-pr

Review a GitHub pull request. The command uses dry-run output by default.

```bash
buckley review-pr 123
buckley review-pr 123 -post
```

Use `-post` only when you want Buckbot to write to GitHub. A posted review adds
an eyes reaction, an intake comment, and the final review.

Buckbot binds review evidence to one PR head and its CI state. Re-run a review
when the head or CI checks change during a long-running pass.

### Prose style (plain language)

Buckley follows [decision 0012](hypha://m31labs/hyphae/decisions/0012-plain-language-writing-standard)
and the [writing-plainly skill](hypha://m31labs/hyphae/skills/writing-plainly).
Commit messages, PR titles and bodies, reviews, merge notes, and decline comments
use guidance for their reader's task; prose findings require reader harm and a
suggested rewrite, while commit headers, the 72-character limit, header repair,
body bullet rules, and PR JSON output stay unchanged.

### serve

Start the local HTTP/WebSocket IPC server (and optional embedded Mission Control UI).

```bash
buckley serve [OPTIONS]
```

**Options:**
| Flag | Default | Description |
|------|---------|-------------|
| `--bind` | `127.0.0.1:4488` | Address to bind |
| `--browser` | `false` | Enable the embedded GoSX Mission Control UI |
| `--assets` | | Optional external static UI override |
| `--allow-origin` | | Additional allowed CORS origins (repeatable) |
| `--require-token` | `false` | Require authentication token |
| `--auth-token` | | Set authentication token |

**Example:**
```bash
# Serve the embedded GoSX Mission Control UI
buckley serve --browser

# Production (with auth)
buckley serve --bind 0.0.0.0:4488 --require-token --browser
```

### remote

Manage remote Buckley sessions.

#### remote attach

Attach to a running remote session.

```bash
buckley remote attach --url <host> --session <id> [OPTIONS]
```

**Options:**
| Flag | Description |
|------|-------------|
| `--url` | Remote Buckley instance URL |
| `--session` | Session ID to attach to |
| `--token` | Authentication token |
| `--basic-auth-user` | Basic auth username |
| `--basic-auth-pass` | Basic auth password |

**Example:**
```bash
buckley remote attach \
  --url https://buckley.example.com \
  --session abc123 \
  --token "$BUCKLEY_IPC_TOKEN"
```

#### remote sessions

List active sessions on a remote instance.

```bash
buckley remote sessions --url <host> [--token <token>]
```

#### remote tokens

Manage API tokens on a remote instance.

```bash
buckley remote tokens list --url <host> --token <admin-token>
buckley remote tokens create --url <host> --name <name> --scope <scope>
buckley remote tokens revoke --url <host> --id <token-id>
```

#### remote login

Authenticate the CLI via a browser-approved ticket flow (recommended for hosted deployments with browser login).

```bash
buckley remote login --url <host> [--label <label>] [--no-browser]
```

#### remote console

Open an interactive shell on a remote session.

```bash
buckley remote console --url <host> --session <id>
```

### config

Manage Buckley configuration.

#### config check

Validate configuration and show diagnostic information.

```bash
buckley config check
```

**Output includes:**
- Configuration file locations and status
- API key validation (masked)
- Dependency checks (git, etc.)
- Validation errors with suggestions

#### config show

Display current effective configuration.

```bash
buckley config show
```

#### config path

Show configuration file paths.

```bash
buckley config path
```

### completion

Generate shell completion scripts.

```bash
buckley completion [bash|zsh|fish]
```

**Installation:**

```bash
# Bash (add to ~/.bashrc)
eval "$(buckley completion bash)"

# Zsh (add to ~/.zshrc)
eval "$(buckley completion zsh)"

# Fish (add to ~/.config/fish/config.fish)
buckley completion fish | source
```

### worktree

Manage git worktrees with optional container support.

#### worktree create

Create a new git worktree.

```bash
buckley worktree create [--container] <branch-name>
```

**Options:**
| Flag | Description |
|------|-------------|
| `--container` | Create with container environment |

### migrate

Apply database migrations.

```bash
buckley migrate
```

Run this after upgrading Buckley to ensure database schema is current.

### resume

Resume a previous session.

```bash
buckley resume <session-id>
```

**Example:**
```bash
# List recent sessions
buckley config show  # Shows session info

# Resume specific session
buckley resume abc123def456
```

### batch

Batch processing commands for CI/CD environments.

#### batch prune-workspaces

Clean up stale batch workspaces.

```bash
buckley batch prune-workspaces [--older-than <duration>]
```

### git-webhook

Start the git webhook listener for regression gates.

```bash
# Local (default bind is loopback)
buckley git-webhook --bind 127.0.0.1:8085

# Remote webhook receiver (requires a shared secret)
buckley git-webhook --bind 0.0.0.0:8085 --secret <webhook-secret>
```

See the [`git_events` configuration](./CONFIGURATION.md#git-events) for the
listener and release-command settings.

### agent-server

Start a small HTTP proxy that bridges editor workflows to the ACP gRPC server.

```bash
buckley agent-server --bind 127.0.0.1:5555 --acp-target 127.0.0.1:50051
```

Connect to a remote ACP server with mTLS:

```bash
buckley agent-server \
  --bind 127.0.0.1:5555 \
  --acp-target acp.example.com:50051 \
  --acp-ca-file ./acp-ca.pem \
  --acp-client-cert ./acp-client.pem \
  --acp-client-key ./acp-client-key.pem
```

### agent

Discover, validate, inspect, and invoke filesystem-first `buckley.agent/v1` profiles and subagents.

```bash
buckley agent init [path]
buckley agent list
buckley agent check [--project|path]
buckley agent show [--project|path]
buckley agent info [--project|path]
buckley agent subagents [--project|path]
buckley agent run [--project|--dry-run|--no-tools] [--effort <level>] <subagent>
```

#### `agent context`

Available since v0.11.7. Run `buckley agent context --query TEXT [--bytes N]` with UTF-8 source on stdin. Input is limited to 1 MiB and the required query to 4,096 bytes. The output limit is 64 to 65,536 bytes and defaults to 1,650. Empty text, NUL bytes and invalid UTF-8 are rejected. A shortened result starts with `[excerpt]` and uses input-relative line numbers. See [context selection and budgets](./context-economy.md) for a reproducible comparison.

#### `agent swarm`

Run a swarm from one Eusocia (`.eus`) definition. The input limit is 1 MiB.
No parent model call is needed. The CLI reads stdin by default.
Pass a `.eus` path positionally or with `--file PATH` (use `--file -` or omit PATH to read stdin). Use `--param K=V` (repeatable) to bind top-level `param` declarations, and pass `--allow-sunset` to permit running `.eus` files marked `lifecycle { status = "sunset" }`. Non-dry-run `.eus` swarms record run and step diagnostics into `.eusocia/history`.

A root group has 1 to 256 workers. Workers appear in request
order in the result. The default active limit is 4 workers.
`max_concurrency` can set the active limit from 1 to 64. A
smaller host limit still applies. Queued workers start as
active workers finish so slots refill without waiting for the
full group. At depth zero the rolling limit is 256 workers per
minute. A nested swarm allows 10 workers per minute per
parent process. The total deadline includes queueing time
through `timeout_seconds`.

A top level `model` applies to workers without their own
model. A top level `effort` applies to workers without their
own effort. A worker value overrides the top level value.
Each worker needs an effective model from one of the two
levels. Per worker fields pass to the swarm core unchanged
and the core validates them.

Some hosts also expose this core through the native
`spawn_subagent` tool with the swarm action.

In normal mode an omitted `allowed_tools` keeps normal child
permissions. An empty `allowed_tools` list disables tools.
A null `allowed_tools` value is rejected. Economy mode allows
one model request per worker with no tools. It uses minimal
effort by default when no effective effort is supplied.
Economy mode rejects a nonempty tool list and a worker
`max_model_requests` above 1.

```bash
cat <<'EUS' | buckley agent swarm --file -
swarm "investigate" {
  model = "openai/gpt-6-luna"
  economy = true
  concurrency = 2
  timeout = 120s

  worker "stream_stall" {
    initial_task = "A client waits for the first chunk from an HTTP stream and times out after 2 seconds near startup under load. Chunk reads then succeed once data starts arriving. Identify the likely cause and a production fix."
  }
  worker "timer_race" {
    initial_task = "A worker rearms a 10 second timer after handling a message and then fires immediately on an old deadline. Identify the likely cause and a production fix."
  }
}
EUS
```

Duplicate keys anywhere in the request are rejected.

Results print as JSON on stdout including partial failures.
Each entry in `data.workers[]` holds a completed answer in
`answer` when the worker finishes in time. A late answer
after the deadline does not replace a timeout result in the
group summary. Worker records list `evidence_refs` for
combined stdout and stderr. Capture spools up to 32 MiB.
Stdout over 256 KiB in the preview counts the worker as
incomplete. Failure exits nonzero with a diagnostic on
stderr. Runs stay durable in Buckley stores under a unique
parent session.

##### Execution modes, overlays & v0.16 controls

- `--execution-mode auto|inproc|process` — Select worker runtime (`auto` defaults to in-process goroutines when safe).
- `--overlay` / `--no-overlay`, `--isolation none|shared|overlay|cell`, `--hydrate` / `--no-hydrate` — Control copy-on-write workspace overlays (or Cells CoW + Landlock/namespace sandboxes with `cell`) and incremental promotion.
- `resources` entries support Canopy declaration slices (`pkg/file.go::decl:Symbol`), unlocking minimal `entity_editor` tools (`read_decl`, `edit_decl`, `edit_decls`).
- `--verification-wrapper WRAPPER` — Wrap `run_verification` commands cleanly; per-command Linux `bwrap` sandboxing isolates shell checks when enabled.
- Swarm v4 request fields & CLI flags: `quality_gates`, `bisect_on_verify_failure`, `model_pool`, `race_models`, `allow_self_spawn`, `worker_defaults`, `auto_context`, `promote_by_initiative`, `--swarm-id ID`, `--detach`, `--resume ID`, `--plan` / `plan [--isolation MODE] [--effort LEVEL] [-o FILE]`, `--param K=V`, `--dry-run`, `--no-scratch`, `--max-verify-concurrency N`, `--promote-by-initiative`, `--auto-repair`, `--repair-model MODEL`, `--max-retries N`, `--fallback-model MODEL`, `--commit-policy all|completed`, `--auto-commit` / `--no-auto-commit`, `--commit-push`, `--progress`, and `--no-handoff`.

##### Swarm Sweet-Spot Defaults (Calibrated)

- **Shared runtime**: `model = "openai/gpt-6-luna"`, `execution_mode = "inproc"`, `elastic = true`, `min_free_mem_mb = 1536`.
- **Recon / read-only (`profile = "recon"`, `isolation = "none"`)**: `max_concurrency = 32..64`, `min_concurrency = 8..12` (tested up to `64/64` in `9.25s`, `250 MB` RSS, `14%` CPU).
- **Write / verify overlays (`profile = "implementer"`, `isolation = "overlay"`)**: `max_concurrency = 8..16`, `min_concurrency = 4`, `verify_mode = "standard"`, `verification_command = "auto"` (rides the 250ms verification train + `::decl:` entity scoping), `max_verify_concurrency = 3`, `commit_policy = "completed"`, `max_tool_calls = 20`. Use explicit file paths in `resources` when workers create new files. Reserve `verify_mode = "batch"` for tightly constrained mechanical waves with `commit_policy = "completed"`.

With `commit_policy = "completed"`, if final verification fails, Buckley isolates the failing changes and verifies the remaining workers together before promoting them.
It withholds excluded workers and their dependents, reports partial failure, and keeps them available for retry.
Set `bisect_on_verify_failure = false` to keep the batch together.
With the default `"all"` policy, active auto-repair, or promotion by initiative, isolation requires an explicit `bisect_on_verify_failure = true`.
The `--no-auto-commit` flag controls Git commits separately.

##### Live control subcommands

Attach to or steer a running swarm via `buckley agent swarm <subcommand> [flags]`:

- Lifecycle & inspection: `list`, `status`, `dashboard`, `watch`, `wait`, `plan`, `diff`
- Steering & memory: `steer`, `enrich`, `redirect`, `recall`, `pause`, `resume`, `add`, `abort`, `scratch`, `grant-scope`

### `eusocia`

Manage, validate, emit, run, and inspect [Eusocia](https://github.com/odvcencio/eusocia) (`.eus`) pipeline and swarm definitions using the built-in `buckley` dialect.

```bash
buckley eusocia check [--allow-sunset] [--param K=V]... [--format text|json] <file.eus>
buckley eusocia fmt [--check|-w] <file.eus>
buckley eusocia emit [--target eusocia-ir-json|github-actions] [--allow-sunset] [--param K=V]... [-o FILE] <file.eus>
buckley eusocia explain [--allow-sunset] [--param K=V]... [--format text|json] <file.eus>
buckley eusocia run [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <file.eus>
buckley eusocia runs [--dir DIR] [--runs-dir DIR] [--status waiting|running|ok|failed] [--pipeline NAME] [--format text|json]
buckley eusocia status [--dir DIR] [--runs-dir DIR] [--events] [--format text|json] <run-or-swarm-id>
buckley eusocia pause [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
buckley eusocia stop [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
buckley eusocia cancel [--dir DIR] [--runs-dir DIR] [--reason TEXT] [--format text|json] <run-or-swarm-id>
buckley eusocia resume [--dir DIR] [--runs-dir DIR] [--history-dir DIR] [--backend corkscrew|json] [--cache-dir DIR] [--no-cache] [--refresh-cache] [--lockfile FILE] [--pipeline NAME] [--param K=V]... [--allow-sunset] [--format text|json] <run-or-swarm-id> [file.eus]
buckley eusocia approve [--dir DIR] [--runs-dir DIR] [--node ID] [--decision approve|reject] [--reason TEXT] [--by NAME] [--format text|json] <run-id>
buckley eusocia signal [--dir DIR] [--runs-dir DIR] [--payload TEXT] [--format text|json] <run-id> <signal-name>
buckley eusocia history [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--format text|json]
buckley eusocia history compact [--dir DIR] [--backend corkscrew|json] --pipeline NAME [--keep-runs N] [--keep-for DUR]
buckley eusocia history search [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] [--kind run|sunset|resolution] [--limit N] [--format text|json] <query>
buckley eusocia history compare [--dir DIR] [--backend corkscrew|json] --pipeline NAME (--from-plan A --to-plan B | --from-env A --to-env B) [--format text|json]
buckley eusocia history at [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--env HASH] --at RFC3339 [--format text|json]
buckley eusocia history flush [--dir DIR] [--backend corkscrew|json]
buckley eusocia history recall [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] [--limit N] [--format text|json] <query>
buckley eusocia cache gc [--dir DIR] [--max-age DUR]
buckley eusocia sunset [--dir DIR] [--backend corkscrew|json] [--pipeline NAME] --reason TEXT [--replaced-by PATH] [--archive-source hash|compressed|full] [--prune-source] <file.eus>
```

- `check` compiles `.eus` under `BuckleyDialect`, enforces `lifecycle` sunset rules (`EUS1702`), binds typed `--param K=V` values, and runs dependency/resource claim checks (`BUC1001`–`BUC1105`).
- `emit --target eusocia-ir-json|github-actions` lowers `.eus` into canonical Eusocia IR JSON or GitHub Actions YAML.
- `run` executes a `swarm` `.eus` definition natively through Buckley's swarm engine (lowering `race`, bounded `loop`, bounded `scatter`, and inline `approve`/`pause`), or executes a `pipeline` `.eus` workflow—including mixed `cell` + `swarm` + `approve` + `shell` graphs—via Eusocia's `local-shell` executor inside a single durable WAL run (`.eusocia/runs`), optional step action caching (`--cache-dir`, `--no-cache`, `--refresh-cache`), and telemetry in embedded CorkscrewDB (or JSON fallback via `--backend json`) under `.eusocia/history`. Suspended or running executions can be inspected and controlled uniformly across both durable WAL runs and Buckley swarms with `runs`, `status [--events]`, `pause`, `stop`/`cancel`, `approve`, `signal`, and `resume <id> [file.eus]`.

#### `agent swarm` over `--tailnet`

Available since v0.11.7.

Repeat `--tailnet` once per peer. The caller distributes workers over the listed peers.

```bash
cat <<'EUS' | buckley agent swarm --tailnet alice@peer-one:/path/to/checkout --tailnet bob@peer-two:/path/to/checkout --file -
swarm "tailnet" {
  model = "openrouter/meta/muse-ember-1.1:free"
  concurrency = 2
  timeout = 5m

  worker "mod" {
    allowed_tools = ["read_file"]
    initial_task = "Read go.mod and identify the required Go version."
  }
  worker "ver" {
    allowed_tools = ["run_verification"]
    initial_task = "Run go test ./pkg/version and report its status."
  }
}
EUS
```

- Use explicitly trusted checkouts at the same Git commit with no tracked changes on the caller and every peer. Files that are untracked or ignored stay local to each host and are not synced.
- Install Tailscale and verify the SSH host key for each peer’s Tailscale IPv4 address. Buckley uses noninteractive SSH with strict host key checking and ignores SSH configuration files.
- Put a native Buckley binary on PATH on each peer with its native config and working model access.
- Buckley assigns workers round robin and sends one batch to each peer, splitting the global concurrency limit across peers. The peer count must not exceed the worker count or `max_concurrency`.
- There is no local fallback and no automatic retry. After a disconnect check the peer directly to confirm whether remote work finished before any manual retry.
- Without `--tailnet-write`, set `allowed_tools` to an empty list or to only `read_file` and `run_verification`, or use economy mode.
- With `--tailnet-write`, remote editing is limited as described under Remote edits below. Verification can execute repository code on the peer.
- JSON output keeps a `peer` field on worker results and preserves partial results from peers that completed.

##### Remote edits

Use `--tailnet-write` to allow `edit_file` on the peer. The following example assumes a Buckley checkout on both machines.

```bash
cat <<'JSON' | buckley agent swarm --tailnet-write --tailnet alice@peer-one:/path/to/checkout --file - > result.json
{
  "model": "openrouter/meta/muse-ember-1.1:free",
  "workers": [
    {"initial_task": "Add a link to docs/CLI.md under Agent Skill in README.md if missing, then run go test ./pkg/version.", "allowed_tools": ["read_file", "edit_file", "run_verification"], "resources": ["README.md"]}
  ],
  "max_concurrency": 1,
  "timeout_seconds": 300
}
JSON
```

- Edited paths must be existing tracked regular files without symlinks. Buckley uses Graft on the peer. Assign each file exclusively to one worker across all peers. Graft locks are peer-local and do not span hosts. There is no shell access.
- Grant `run_verification` for a successful check after the last edit. Without one, Buckley reports the task as incomplete. Verification runs repository code, so use a checkout you trust.
- Edits remain on the peer checkout and are not applied automatically. Even failed workers may return `data.patches` keyed by peer, capped at 4 MiB of UTF-8 per patch. If the patch exceeds the cap or cannot be encoded, recover it from the peer.
- After a disconnect, inspect the peer directly. Commit or clean its changes there before reusing that checkout.

Review the returned diff and check that it applies on the caller. Use the exact peer name supplied to `--tailnet`. The `-j` option preserves the final newline without adding one.

```bash
jq -je '.data.patches["alice@peer-one:/path/to/checkout"]' result.json > peer.patch
git apply --stat peer.patch
git apply --check peer.patch
```

### acp

Start the Agent Client Protocol (ACP) stdio agent for editor integrations (Zed, JetBrains, Neovim).

```bash
buckley acp [--workdir dir] [--log file]
```

### lsp

Start the LSP stdio bridge server, optionally connecting to an ACP coordinator over plaintext or TLS/mTLS.

```bash
buckley lsp [--coordinator host:port] [--agent-id id] [--timeout 30s]
buckley lsp --coordinator acp.example.com:9090 --tls --tls-ca-file ./ca.pem
```

### attach

Join a running local session over loopback gRPC. Omit the session ID to list active attachable sessions.

```bash
buckley attach
buckley attach <session-id>
buckley attach <session-id> --tui
```

### doctor

Create, run, or inspect chat health checks and diagnostic runs.

```bash
buckley doctor chat init
buckley doctor chat
buckley doctor chat runs
buckley doctor chat -project
```

### hunt

Scan a repository for concrete improvement suggestions and code quality hotspots.

```bash
buckley hunt [--dir path]
```

### dream

Analyze repository structure and architecture, identify gaps, generate improvement ideas, or print a prioritized improvement plan summary.

```bash
buckley dream [--dir path]
buckley dream --ideas
buckley dream --plan
```

### info

Inspect the resolved Buckley harness configuration, active providers, and runtime capabilities.

```bash
buckley info
buckley info --json
```

### rules

Inspect, validate, and evaluate Arbiter `.arb` rule domains and fact contracts.

```bash
buckley rules list
buckley rules check <file.arb>
buckley rules eval <domain> <facts.json>
buckley rules facts [domain]
```

### skills

Create, list, and inspect workflow skills.

```bash
buckley skills init <name>
buckley skills list
buckley skills show <name>
```

### trust

Inspect or update project trust decisions for the current repository. Worktree trust is
per checkout so linked worktrees do not inherit trust from the main checkout. The status
form below is read only and reports trust for each worktree without changing any
decision. Review each checkout before granting access.

```bash
buckley trust status
buckley trust status --worktrees [path]
buckley trust allow <path>
buckley trust deny
buckley trust reset
```

`run_verification` accepts `GOOS=js` or `GOOS=wasip1` paired with `GOARCH=wasm` for Go
only. The `-exec` flag and the `-o` flag remain excluded.

### db

Manage the local SQLite state database safely.

```bash
buckley db backup --out ./buckley.db.bak
buckley db restore --in ./buckley.db.bak --force
buckley db cleanup [--dry-run]
```

### session

Export recorded session transcripts to JSON or Markdown.

```bash
buckley session export <session-id> --format markdown
buckley session export <session-id> --format json
```

### models

Refresh cached model capability and pricing metadata from `models.dev`.

```bash
buckley models refresh [--dry-run]
```

### recall

Query or append to CorkScrewDB repository scratch memory and recorded gotchas without waking a model.

```bash
buckley recall [--dir DIR] [--query/-q TEXT] [--put-gotcha TEXT] [--kind K] [--file F] [--symbol S] [--limit/-n N] [--lexical-only] [--json] [QUERY]
```

### image

Generate or edit an image with Nano Banana 3 (`google/gemini-nano-banana-3`)
through the Gemini API. Needs `GEMINI_API_KEY` or `GOOGLE_API_KEY`. Prints
each written path, then the token usage and cost.

```bash
buckley image -o banner.png -aspect 16:9 -size 2K "flat vector banner of a robot"
buckley image -o edited.png -ref photo.jpg "remove the background"
```

The file extension follows the returned format (often JPEG). Flags: `-aspect`,
`-size` (1K, 2K, 4K, 8K), `-effort` (minimal, medium, high), `-ref`
(repeatable), `-model`, `-timeout`.

## Interactive Commands

When running in interactive mode, use `/` prefix for commands:

| Command | Description |
|---------|-------------|
| `/help` | List all commands |
| `/quit`, `/exit` | Exit Buckley |
| `/clear` | Clear conversation |
| `/new` | Start new session |
| `/plan <name> <desc>` | Create feature plan |
| `/execute [task-id]` | Execute plan or task |
| `/status` | Show current status |
| `/plans` | List available plans |
| `/resume <plan-id>` | Resume a plan |
| `/pr` | Generate pull request |
| `/hunt` | Scan for code improvements |
| `/dream` | Get architectural ideas |
| `/search <query>` | Semantic code search |
| `/tools` | List available tools |
| `/models [filter]` | List available models |
| `/model <id>` | Switch models for subsequent turns in this conversation |
| `/effort [level]` | Show or change reasoning effort |
| `/agent spawn [@name] [--model <id>] [--effort <level>] [--budget <usd>] <task>` | Start a subagent with its own model, effort and spend limit |
| `/consult <model> [--effort <level>] [--budget <usd>] <question>` | Ask another model without interrupting the active request. The consultant receives the question only, with tools disabled, and the report enters the conversation at the next request boundary. |
| `/usage` | Show token/cost statistics |
| `/history [count]` | Show conversation history |
| `/export [file]` | Export conversation |
| `/config` | Show configuration |
| `/agents init` | Create AGENTS.md template |
| `/agents show` | Display project rules |
| `/agents reload` | Reload AGENTS.md |
| `/services status` | Show container service status |
| `/services up` | Start all services |
| `/services down [-v]` | Stop services |
| `/deps status` | Check dependency updates |
| `/sessions complete [id]` | Mark session completed |
| `/workflow status` | Show workflow state |
| `/workflow pause <note>` | Pause automation |
| `/workflow resume <note>` | Resume automation |

## Environment Variables

### Required

| Variable | Description |
|----------|-------------|
| `OPENROUTER_API_KEY` | OpenRouter API key (recommended) |

**Alternative providers** (set one or more):
- `OPENAI_API_KEY` - OpenAI API key
- `ANTHROPIC_API_KEY` - Anthropic API key
- `GOOGLE_API_KEY` or `GEMINI_API_KEY` - Gemini API key

### Optional

| Variable | Description |
|----------|-------------|
| `BUCKLEY_MODEL_PLANNING` | Override planning model |
| `BUCKLEY_MODEL_EXECUTION` | Override execution model |
| `BUCKLEY_MODEL_REVIEW` | Override review model |
| `BUCKLEY_MODEL_COMMIT` | Override model for `buckley commit` |
| `BUCKLEY_MODEL_PR` | Override model for `buckley pr` |
| `BUCKLEY_ONESHOT_BACKEND` | Default one-shot backend: `api`, `codex`, `claude`, or `antigravity` (`agy`) |
| `BUCKLEY_COMMIT_BACKEND` | Override backend for `commit` |
| `BUCKLEY_PR_BACKEND` | Override backend for `pr` |
| `BUCKLEY_AGY_COMMAND` | Override Antigravity CLI (`agy`) command path |
| `BUCKLEY_ANTIGRAVITY_COMMAND` | Fallback override for Antigravity CLI (`agy`) command path |
| `BUCKLEY_EFFORT_COMMIT` | Reasoning effort for `commit` |
| `BUCKLEY_EFFORT_PR` | Reasoning effort for `pr` and `pr merge` |
| `BUCKLEY_EFFORT_REVIEW` | Reasoning effort for `review`, `review-pr`, and `buckbot` |
| `BUCKLEY_ONESHOT_EFFORT` | Fallback effort: `low`, `medium`, `high`, `xhigh`, or `max` |
| `BUCKLEY_PROMPT_COMMIT` | Custom commit prompt template |
| `BUCKLEY_PROMPT_PR` | Custom PR prompt template |
| `BUCKLEY_ONESHOT_DATA_POLICY` | `commit`/`pr` OpenRouter privacy mode: `none` (default), `zdr`, or `deny` |
| `BUCKLEY_PR_BASE` | Override PR base branch |
| `BUCKLEY_TRUST_LEVEL` | Trust level: conservative, balanced, autonomous |
| `BUCKLEY_APPROVAL_MODE` | Approval mode: ask, safe, auto, yolo |
| `BUCKLEY_CODE_MODE` | Enable audited code mode for interactive or one-shot use |
| `BUCKLEY_ADAPTIVE_PROTOCOL_MODE` | Override adaptive protocol mode: legacy, shadow, or dynamic |
| `BUCKLEY_USE_TOON` | Enable TOON encoding (true/false) |
| `BUCKLEY_DISABLE_TOON` | Disable TOON encoding (true/false) |
| `BUCKLEY_QUIET` | Suppress non-essential output |
| `BUCKLEY_IPC_TOKEN` | IPC authentication token |
| `BUCKLEY_BASIC_AUTH_ENABLED` | Enable basic auth (true/false) |
| `BUCKLEY_BASIC_AUTH_USER` | Basic auth username |
| `BUCKLEY_BASIC_AUTH_PASSWORD` | Basic auth password |
| `BUCKLEY_SANDBOX` | Container mode: container, host, off |
| `BUCKLEY_REMOTE_BRANCH` | Default remote branch for pushes |
| `BUCKLEY_REMOTE_NAME` | Default remote name (default: origin) |
| `NO_COLOR` | Disable colored output |

## Examples

### Basic Usage

```bash
# Start interactive session
buckley

# Quick question (one-shot)
buckley -p "How do I implement pagination in this API?"

# Generate commit for staged changes
git add -p && buckley commit

# Create PR for current branch
buckley pr
```

### CI/CD Integration

```bash
# Execute a specific task in CI
buckley execute-task \
  --plan feature-auth \
  --task implement-jwt \
  --remote-branch automation/feature-auth

# Run without interaction
buckley --quiet -p "Run tests and fix any failures"
```

### Remote Development

```bash
# Start server for team access
buckley serve \
  --bind 0.0.0.0:4488 \
  --require-token \
  --browser

# Connect from another machine
buckley remote attach \
  --url https://buckley.example.com \
  --session $SESSION_ID \
  --token $BUCKLEY_IPC_TOKEN
```

### Scripting

```bash
#!/bin/bash
# Automated code review script

# Check for uncommitted changes
if ! git diff --quiet; then
  echo "Reviewing changes..."
  buckley --quiet -p "Review the following diff for issues: $(git diff)"
fi
```

## See Also

- [Configuration Reference](CONFIGURATION.md)
- [Context Economy](context-economy.md)
- [Agent Architecture](agent-architecture.md)
- [Code Mode](code-mode.md)
- [Troubleshooting](troubleshooting.md)
- [Running Durable Goals](goals.md)
- [Mission Control](MISSION_CONTROL.md)
