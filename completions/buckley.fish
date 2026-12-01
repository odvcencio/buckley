# Fish completion for buckley
# Install by copying to ~/.config/fish/completions/buckley.fish

# Disable file completions for all commands
complete -c buckley -f

# Global flags
complete -c buckley -l version -s v -d 'Show version'
complete -c buckley -l help -s h -d 'Show help'
complete -c buckley -s p -d 'Run prompt in one-shot mode' -r
complete -c buckley -l config -s c -d 'Use custom config file' -rF
complete -c buckley -l quiet -s q -d 'Suppress non-essential output'
complete -c buckley -l no-color -d 'Disable colored output'
complete -c buckley -l plain -d 'Read piped stdin for one-shot execution'
complete -c buckley -l no-tui -d 'Disable rich TUI mode for piped input'
complete -c buckley -l tui -d 'Use rich TUI interface'
complete -c buckley -l code-mode -d 'Offer audited exec_program for batched analysis'
complete -c buckley -l agent -d 'Load a runtime agent profile' -rF
complete -c buckley -l model -s m -d 'Override execution model' -r
complete -c buckley -l task-intent -d 'One-shot completion contract' -xa 'unknown read_only mutation'
complete -c buckley -l tools -d 'Limit one-shot model tools' -r
complete -c buckley -l encoding -d 'Override serialization format' -xa 'json toon'
complete -c buckley -l json -d 'Shortcut for --encoding json'

# Subcommands
complete -c buckley -n '__fish_use_subcommand' -a plan -d 'Create a new feature plan'
complete -c buckley -n '__fish_use_subcommand' -a execute -d 'Execute a plan or resume execution'
complete -c buckley -n '__fish_use_subcommand' -a execute-task -d 'Execute a single task (for batch workers)'
complete -c buckley -n '__fish_use_subcommand' -a commit -d 'Generate and create a structured commit'
complete -c buckley -n '__fish_use_subcommand' -a pr -d 'Generate and create or merge a pull request'
complete -c buckley -n '__fish_use_subcommand' -a review -d 'Review local changes with repository context'
complete -c buckley -n '__fish_use_subcommand' -a review-pr -d 'Review a GitHub pull request'
complete -c buckley -n '__fish_use_subcommand' -a buckbot -d 'Run Buckley review agent'
complete -c buckley -n '__fish_use_subcommand' -a experiment -d 'Run and compare model experiments'
complete -c buckley -n '__fish_use_subcommand' -a eval -d 'Run project chat evaluation scenarios'
complete -c buckley -n '__fish_use_subcommand' -a serve -d 'Start local HTTP/WebSocket IPC server'
complete -c buckley -n '__fish_use_subcommand' -a attach -d 'Join a running local session over loopback gRPC'
complete -c buckley -n '__fish_use_subcommand' -a goal -d 'Record, run, and inspect durable goals'
complete -c buckley -n '__fish_use_subcommand' -a remote -d 'Manage remote Buckley sessions'
complete -c buckley -n '__fish_use_subcommand' -a batch -d 'Run batch processing commands'
complete -c buckley -n '__fish_use_subcommand' -a git-webhook -d 'Listen for git webhook events'
complete -c buckley -n '__fish_use_subcommand' -a agent -d 'Manage and run project agent profiles'
complete -c buckley -n '__fish_use_subcommand' -a agent-server -d 'Start HTTP proxy for ACP editor workflows'
complete -c buckley -n '__fish_use_subcommand' -a lsp -d 'Start LSP bridge server on stdio'
complete -c buckley -n '__fish_use_subcommand' -a acp -d 'Start ACP agent on stdio'
complete -c buckley -n '__fish_use_subcommand' -a hunt -d 'Scan codebase for improvement suggestions'
complete -c buckley -n '__fish_use_subcommand' -a dream -d 'Analyze architecture, gaps, ideas, and plans'
complete -c buckley -n '__fish_use_subcommand' -a info -d 'Inspect resolved harness configuration'
complete -c buckley -n '__fish_use_subcommand' -a skills -d 'Create, list, or inspect workflow skills'
complete -c buckley -n '__fish_use_subcommand' -a config -d 'Manage Buckley configuration'
complete -c buckley -n '__fish_use_subcommand' -a trust -d 'Inspect or update project trust'
complete -c buckley -n '__fish_use_subcommand' -a doctor -d 'Run chat health checks and diagnostics'
complete -c buckley -n '__fish_use_subcommand' -a completion -d 'Generate shell completion scripts'
complete -c buckley -n '__fish_use_subcommand' -a worktree -d 'Manage git worktrees'
complete -c buckley -n '__fish_use_subcommand' -a rules -d 'Inspect and evaluate Arbiter rule domains'
complete -c buckley -n '__fish_use_subcommand' -a migrate -d 'Apply database migrations'
complete -c buckley -n '__fish_use_subcommand' -a db -d 'Backup, restore, or clean up SQLite state'
complete -c buckley -n '__fish_use_subcommand' -a resume -d 'Resume a previous session'
complete -c buckley -n '__fish_use_subcommand' -a session -d 'Export session transcripts'
complete -c buckley -n '__fish_use_subcommand' -a models -d 'Refresh model capability metadata'

# serve subcommand
complete -c buckley -n '__fish_seen_subcommand_from serve' -l bind -d 'Bind address (host:port)'
complete -c buckley -n '__fish_seen_subcommand_from serve' -l browser -d 'Enable embedded Mission Control UI'
complete -c buckley -n '__fish_seen_subcommand_from serve' -l require-token -d 'Require authentication token'
complete -c buckley -n '__fish_seen_subcommand_from serve' -l basic-auth-user -d 'Basic auth username'
complete -c buckley -n '__fish_seen_subcommand_from serve' -l basic-auth-pass -d 'Basic auth password'

# remote subcommand
complete -c buckley -n '__fish_seen_subcommand_from remote' -a attach -d 'Attach to a remote session'
complete -c buckley -n '__fish_seen_subcommand_from remote' -a sessions -d 'List active remote sessions'
complete -c buckley -n '__fish_seen_subcommand_from remote' -a tokens -d 'Manage remote API tokens'
complete -c buckley -n '__fish_seen_subcommand_from remote' -a login -d 'Authenticate via browser ticket flow'
complete -c buckley -n '__fish_seen_subcommand_from remote' -a console -d 'Open interactive console on a remote session'
complete -c buckley -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from attach' -l url -d 'Remote host URL'
complete -c buckley -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from attach' -l session -d 'Session ID'
complete -c buckley -n '__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from attach' -l token -d 'Authentication token'

# execute-task subcommand
complete -c buckley -n '__fish_seen_subcommand_from execute-task' -l plan -d 'Plan ID'
complete -c buckley -n '__fish_seen_subcommand_from execute-task' -l task -d 'Task ID'
complete -c buckley -n '__fish_seen_subcommand_from execute-task' -l remote-branch -d 'Remote branch'

# worktree subcommand
complete -c buckley -n '__fish_seen_subcommand_from worktree' -a create -d 'Create a new worktree'
complete -c buckley -n '__fish_seen_subcommand_from worktree' -a list -d 'List worktrees'
complete -c buckley -n '__fish_seen_subcommand_from worktree' -a delete -d 'Delete a worktree'
complete -c buckley -n '__fish_seen_subcommand_from worktree; and __fish_seen_subcommand_from create' -l container -d 'Enable container support'

# lsp subcommand
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l coordinator -d 'ACP coordinator address'
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l agent-id -d 'Agent ID for ACP registration'
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l timeout -d 'Coordinator connection timeout'
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l tls -d 'Use TLS for coordinator connection'
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l tls-ca-file -d 'PEM CA bundle for TLS' -rF
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l tls-client-cert -d 'PEM client certificate for mTLS' -rF
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l tls-client-key -d 'PEM client private key for mTLS' -rF
complete -c buckley -n '__fish_seen_subcommand_from lsp' -l tls-server-name -d 'Override TLS server name'

# dream subcommand
complete -c buckley -n '__fish_seen_subcommand_from dream' -l dir -d 'Root directory to analyze' -rF
complete -c buckley -n '__fish_seen_subcommand_from dream' -l ideas -d 'Generate improvement ideas'
complete -c buckley -n '__fish_seen_subcommand_from dream' -l plan -d 'Generate prioritized improvement plan summary'
