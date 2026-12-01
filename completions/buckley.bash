# Bash completion for buckley
# Source this file or add to ~/.bashrc:
#   source /path/to/buckley.bash
# Or install to system:
#   cp buckley.bash /etc/bash_completion.d/buckley

_buckley_completions() {
    local cur prev words cword
    _init_completion || return

    local commands="plan execute execute-task commit pr review review-pr buckbot experiment eval serve attach goal remote batch git-webhook agent agent-server lsp acp hunt dream info skills config trust doctor completion worktree rules migrate db resume session models"
    local global_flags="--version -v --help -h -p -c --config -q --quiet --no-color --plain --no-tui --tui --code-mode --agent -m --model --task-intent --tools --encoding --json"

    # Subcommand-specific flags and subcommands
    local serve_flags="--bind --browser --assets --allow-origin --require-token --auth-token --basic-auth-user --basic-auth-pass"
    local remote_cmds="attach sessions tokens login console"
    local execute_task_flags="--plan --task --remote-branch --remote-name --push"
    local worktree_cmds="create list delete --container"
    local agent_cmds="init list check show info subagents run"
    local experiment_cmds="run list show diff compare replay profile promote"
    local eval_cmds="list run init runs show"
    local goal_cmds="start run status report list"
    local config_cmds="check show path"
    local trust_cmds="status allow deny reset"
    local rules_cmds="list check eval facts"
    local skills_cmds="init list show"
    local db_cmds="backup restore cleanup"
    local lsp_flags="--coordinator --agent-id --timeout --tls --tls-ca-file --tls-client-cert --tls-client-key --tls-server-name --tls-insecure-skip-verify"
    local dream_flags="--dir --ideas --plan"

    case "${prev}" in
        buckley)
            COMPREPLY=($(compgen -W "${commands} ${global_flags}" -- "${cur}"))
            return 0
            ;;
        --encoding)
            COMPREPLY=($(compgen -W "json toon" -- "${cur}"))
            return 0
            ;;
        --task-intent)
            COMPREPLY=($(compgen -W "unknown read_only mutation" -- "${cur}"))
            return 0
            ;;
        serve)
            COMPREPLY=($(compgen -W "${serve_flags}" -- "${cur}"))
            return 0
            ;;
        remote)
            COMPREPLY=($(compgen -W "${remote_cmds}" -- "${cur}"))
            return 0
            ;;
        attach)
            COMPREPLY=($(compgen -W "--tui --url --session --token" -- "${cur}"))
            return 0
            ;;
        execute-task)
            COMPREPLY=($(compgen -W "${execute_task_flags}" -- "${cur}"))
            return 0
            ;;
        worktree)
            COMPREPLY=($(compgen -W "${worktree_cmds}" -- "${cur}"))
            return 0
            ;;
        agent)
            COMPREPLY=($(compgen -W "${agent_cmds}" -- "${cur}"))
            return 0
            ;;
        experiment)
            COMPREPLY=($(compgen -W "${experiment_cmds}" -- "${cur}"))
            return 0
            ;;
        eval)
            COMPREPLY=($(compgen -W "${eval_cmds}" -- "${cur}"))
            return 0
            ;;
        goal)
            COMPREPLY=($(compgen -W "${goal_cmds}" -- "${cur}"))
            return 0
            ;;
        config)
            COMPREPLY=($(compgen -W "${config_cmds}" -- "${cur}"))
            return 0
            ;;
        trust)
            COMPREPLY=($(compgen -W "${trust_cmds}" -- "${cur}"))
            return 0
            ;;
        rules)
            COMPREPLY=($(compgen -W "${rules_cmds}" -- "${cur}"))
            return 0
            ;;
        skills)
            COMPREPLY=($(compgen -W "${skills_cmds}" -- "${cur}"))
            return 0
            ;;
        db)
            COMPREPLY=($(compgen -W "${db_cmds}" -- "${cur}"))
            return 0
            ;;
        session)
            COMPREPLY=($(compgen -W "export" -- "${cur}"))
            return 0
            ;;
        models)
            COMPREPLY=($(compgen -W "refresh" -- "${cur}"))
            return 0
            ;;
        doctor)
            COMPREPLY=($(compgen -W "chat" -- "${cur}"))
            return 0
            ;;
        completion)
            COMPREPLY=($(compgen -W "bash zsh fish" -- "${cur}"))
            return 0
            ;;
        lsp)
            COMPREPLY=($(compgen -W "${lsp_flags}" -- "${cur}"))
            return 0
            ;;
        dream)
            COMPREPLY=($(compgen -W "${dream_flags}" -- "${cur}"))
            return 0
            ;;
        --bind|--url|--session|--plan|--task|--remote-branch|--basic-auth-user|--basic-auth-pass|--config|-c|--model|-m|--agent|--tools|--coordinator|--agent-id|--timeout|--dir)
            return 0
            ;;
    esac

    if [[ "${cur}" == -* ]]; then
        COMPREPLY=($(compgen -W "${global_flags}" -- "${cur}"))
    else
        COMPREPLY=($(compgen -W "${commands}" -- "${cur}"))
    fi
}

complete -F _buckley_completions buckley
