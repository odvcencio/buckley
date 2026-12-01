#compdef buckley

# Zsh completion for buckley
# Install by adding to ~/.zshrc:
#   fpath=(/path/to/completions $fpath)
#   autoload -Uz compinit && compinit
# Or copy to a directory in your fpath:
#   cp buckley.zsh ~/.zsh/completions/_buckley

_buckley() {
    local -a commands
    local -a global_flags

    commands=(
        'plan:Create a new feature plan'
        'execute:Execute a plan or resume execution'
        'execute-task:Execute a single task (for batch workers)'
        'commit:Generate and create a structured commit'
        'pr:Generate and create or merge a pull request'
        'review:Review local changes with repository context'
        'review-pr:Review a GitHub pull request'
        'buckbot:Run Buckley review agent'
        'experiment:Run and compare model experiments'
        'eval:Run project chat evaluation scenarios'
        'serve:Start local HTTP/WebSocket IPC server'
        'attach:Join a running local session over loopback gRPC'
        'goal:Record, run, and inspect durable goals'
        'remote:Manage remote Buckley sessions'
        'batch:Run batch processing commands'
        'git-webhook:Listen for git webhook events'
        'agent:Manage and run project agent profiles'
        'agent-server:Start HTTP proxy for ACP editor workflows'
        'lsp:Start LSP bridge server on stdio'
        'acp:Start ACP agent on stdio'
        'hunt:Scan codebase for improvement suggestions'
        'dream:Analyze architecture, gaps, ideas, and plans'
        'info:Inspect resolved harness configuration'
        'skills:Create, list, or inspect workflow skills'
        'config:Manage Buckley configuration'
        'trust:Inspect or update project trust'
        'doctor:Run chat health checks and diagnostics'
        'completion:Generate shell completion scripts'
        'worktree:Manage git worktrees'
        'rules:Inspect and evaluate Arbiter rule domains'
        'migrate:Apply database migrations'
        'db:Backup, restore, or clean up SQLite state'
        'resume:Resume a previous session'
        'session:Export session transcripts'
        'models:Refresh model capability metadata'
    )

    global_flags=(
        '--version[Show version]::'
        '-v[Show version]::'
        '--help[Show help]::'
        '-h[Show help]::'
        '-p[Run prompt in one-shot mode]:prompt:'
        '-c[Use custom config file]:file:_files'
        '--config[Use custom config file]:file:_files'
        '-q[Suppress non-essential output]::'
        '--quiet[Suppress non-essential output]::'
        '--no-color[Disable colored output]::'
        '--plain[Read piped stdin for one-shot execution]::'
        '--no-tui[Disable rich TUI mode for piped input]::'
        '--tui[Use rich TUI interface]::'
        '--code-mode[Offer audited exec_program for batched analysis]::'
        '--agent[Load a runtime agent profile]:file:_files'
        '-m[Override execution model]:model:'
        '--model[Override execution model]:model:'
        '--task-intent[One-shot completion contract]:intent:(unknown read_only mutation)'
        '--tools[Limit one-shot model tools]:tools:'
        '--encoding[Override serialization format]:format:(json toon)'
        '--json[Shortcut for --encoding json]::'
    )

    _arguments -C \
        '1: :->command' \
        '*:: :->args' \
        && return 0

    case $state in
        command)
            _describe -t commands 'buckley commands' commands
            _describe -t flags 'global flags' global_flags
            ;;
        args)
            case $words[1] in
                serve)
                    _arguments \
                        '--bind[Bind address]:address:' \
                        '--browser[Enable embedded Mission Control UI]::' \
                        '--require-token[Require authentication token]::' \
                        '--basic-auth-user[Basic auth username]:username:' \
                        '--basic-auth-pass[Basic auth password]:password:'
                    ;;
                remote)
                    local -a remote_cmds
                    remote_cmds=(
                        'attach:Attach to a remote session'
                        'sessions:List active remote sessions'
                        'tokens:Manage remote API tokens'
                        'login:Authenticate via browser ticket flow'
                        'console:Open interactive console on a remote session'
                    )
                    _describe -t remote-commands 'remote commands' remote_cmds

                    if [[ $words[2] == "attach" ]]; then
                        _arguments \
                            '--url[Remote host URL]:url:' \
                            '--session[Session ID]:session:' \
                            '--token[Authentication token]:token:'
                    fi
                    ;;
                execute-task)
                    _arguments \
                        '--plan[Plan ID]:plan:' \
                        '--task[Task ID]:task:' \
                        '--remote-branch[Remote branch]:branch:'
                    ;;
                worktree)
                    local -a worktree_cmds
                    worktree_cmds=(
                        'create:Create a new worktree'
                        'list:List worktrees'
                        'delete:Delete a worktree'
                    )
                    _describe -t worktree-commands 'worktree commands' worktree_cmds

                    if [[ $words[2] == "create" ]]; then
                        _arguments \
                            '--container[Enable container support]::'
                    fi
                    ;;
                lsp)
                    _arguments \
                        '--coordinator[ACP coordinator address]:address:' \
                        '--agent-id[Agent ID for ACP registration]:id:' \
                        '--timeout[Coordinator connection timeout]:duration:' \
                        '--tls[Use TLS for coordinator connection]::' \
                        '--tls-ca-file[PEM CA bundle for TLS]:file:_files' \
                        '--tls-client-cert[PEM client certificate for mTLS]:file:_files' \
                        '--tls-client-key[PEM client private key for mTLS]:file:_files' \
                        '--tls-server-name[Override TLS server name]:name:'
                    ;;
                dream)
                    _arguments \
                        '--dir[Root directory to analyze]:dir:_files -/' \
                        '--ideas[Generate improvement ideas]::' \
                        '--plan[Generate prioritized improvement plan summary]::'
                    ;;
                *)
                    _arguments $global_flags
                    ;;
            esac
            ;;
    esac
}

_buckley "$@"
