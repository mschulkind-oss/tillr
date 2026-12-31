# git.sh — shared git state rules (D-LS5). POSIX sh.
#
# Active only when the run delivers by landing (TILLR_GIT_LANDING=1) and the repository the command
# addresses is the live one: its --git-common-dir equals $TILLR_REPO_COMMON_DIR, or a local push
# destination does. Every other repository (a `git init` fixture in $TMPDIR) goes straight to the
# next git on PATH.

# shim__git_scan args...: splits the global options from the subcommand.
#   __gq    the global options, shell-quoted     __gsub   the subcommand ("" when none)
#   __grest the arguments after the subcommand, shell-quoted
shim__git_scan() {
    __gq= __gsub= __grest=
    while [ $# -gt 0 ]; do
        case $1 in
            -C | -c | --git-dir | --work-tree | --namespace | --super-prefix | --config-env)
                [ $# -ge 2 ] || return 0
                __gq="$__gq $(shim__q "$1") $(shim__q "$2")"
                shift 2
                ;;
            -*)
                __gq="$__gq $(shim__q "$1")"
                shift
                ;;
            *)
                __gsub=$1
                shift
                for __gs_a in "$@"; do __grest="$__grest $(shim__q "$__gs_a")"; done
                return 0
                ;;
        esac
    done
}

# shim__git_run <args...>: the real git with the caller's global options.
shim__git_run() {
    eval "\"\$__greal\" $__gq \"\$@\""
}

# shim__git_common <dir-or-empty>: the physical common directory of the repository at <dir>
# (the caller's own when empty); empty output when it is not a repository.
shim__git_common_of() {
    if [ -n "$1" ]; then
        __gc=$("$__greal" -C "$1" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 1
    else
        __gc=$(shim__git_run rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 1
    fi
    [ -n "$__gc" ] || return 1
    (cd -P -- "$__gc" 2>/dev/null && pwd -P)
}

# shim__git_primary_mutation <subcommand>: a command that moves a checkout's HEAD, branch, index or files.
shim__git_primary_mutation() {
    case $1 in
        commit | update-ref | checkout | switch | reset) return 0 ;;
        merge | cherry-pick | revert | rebase | pull | am) return 0 ;;
        stash | restore | clean) return 0 ;;
    esac
    return 1
}

# shim__git_targets_primary_checkout: the invocation uses the primary checkout's files or its git
# directory. Both count: --git-dir=<primary>/.git run from a lane has the lane as its top directory but
# moves the primary's HEAD, index and branch.
shim__git_targets_primary_checkout() {
    [ -n "${TILLR_REPO_ROOT:-}" ] || return 1
    [ -n "${TILLR_TARGET_DIR:-}" ] || return 1
    [ "$TILLR_TARGET_DIR" != "$TILLR_REPO_ROOT" ] || return 1
    # --show-toplevel fails inside a git directory, which the second comparison still covers.
    if __gt=$(shim__git_run rev-parse --show-toplevel 2>/dev/null) && [ -n "$__gt" ]; then
        __gt=$(cd -P -- "$__gt" 2>/dev/null && pwd -P) || __gt=
        [ "$__gt" = "$TILLR_REPO_ROOT" ] && return 0
    fi
    __gt=$(shim__git_run rev-parse --absolute-git-dir 2>/dev/null) || return 1
    __gt=$(cd -P -- "$__gt" 2>/dev/null && pwd -P) || return 1
    # The caller's GIT_DIR family would otherwise answer for a different repository.
    __gt_primary=$(
        unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR
        "$__greal" -C "$TILLR_REPO_ROOT" rev-parse --absolute-git-dir 2>/dev/null
    ) || return 1
    __gt_primary=$(cd -P -- "$__gt_primary" 2>/dev/null && pwd -P) || return 1
    [ -n "$__gt" ] && [ "$__gt" = "$__gt_primary" ]
}

# shim__git_branch_protected <name>: a branch the lane must not move (name without refs/heads/).
shim__git_branch_protected() {
    case $1 in
        main | patch/*) return 0 ;;
        tillr/*)
            [ -n "${TILLR_LANE_BRANCH:-}" ] || return 1
            [ "$1" = "$TILLR_LANE_BRANCH" ] && return 1
            return 0
            ;;
    esac
    return 1
}

# shim__git_ref_protected <ref>
shim__git_ref_protected() {
    case $1 in
        refs/tillr/*) return 0 ;;
        refs/heads/*) shim__git_branch_protected "${1#refs/heads/}" ;;
        heads/*) shim__git_branch_protected "${1#heads/}" ;;
        refs/*) return 1 ;;
        HEAD)
            __gr_cur=$(shim__git_run symbolic-ref -q HEAD 2>/dev/null) || return 1
            shim__git_branch_protected "${__gr_cur#refs/heads/}"
            ;;
        *) shim__git_branch_protected "$1" ;;
    esac
}

# shim__git_current_protected: HEAD is a branch the lane must not move.
shim__git_current_protected() {
    __gc_cur=$(shim__git_run symbolic-ref -q HEAD 2>/dev/null) || return 1
    shim__git_branch_protected "${__gc_cur#refs/heads/}"
}

shim__git_deny() { # rule why remedy target
    SHIM_RULE=$1 SHIM_WHY=$2 SHIM_REMEDY=$3 SHIM_HIT=${4:-}
    return 1
}

shim__git_judge_update_ref() {
    while [ $# -gt 0 ]; do
        case $1 in
            -m) shift ;;
            --stdin)
                shim__git_deny update-ref "update-ref --stdin cannot be checked against the live repository's protected refs" \
                    "name each ref on the command line, on your own branch only" "--stdin"
                return
                ;;
            -*) ;;
            *)
                if shim__git_ref_protected "$1"; then
                    shim__git_deny update-ref "$1 is a protected ref of the live repository (refs/tillr/*, main, patch/*, trunk HEAD, or another lane's branch)" \
                        "move only refs/heads/${TILLR_LANE_BRANCH:-<your lane branch>}; refs in a git init fixture under \$TMPDIR are unrestricted" "$1"
                    return
                fi
                return 0
                ;;
        esac
        shift
    done
    return 0
}

shim__git_judge_branch() {
    __gb_mut=0 __gb_list=0 __gb_names=
    while [ $# -gt 0 ]; do
        case $1 in
            -d | -D | --delete) __gb_mut=3 ;;
            -m | -M | --move | -c | -C | --copy) [ "$__gb_mut" = 3 ] || __gb_mut=2 ;;
            -f | --force | --edit-description | --unset-upstream | --set-upstream-to=*) [ "$__gb_mut" = 0 ] && __gb_mut=1 ;;
            -u)
                [ "$__gb_mut" = 0 ] && __gb_mut=1
                [ $# -gt 1 ] && shift
                ;;
            --set-upstream-to)
                [ "$__gb_mut" = 0 ] && __gb_mut=1
                [ $# -gt 1 ] && shift
                ;;
            -l | --list | -a | -r | --show-current | -v | -vv | --verbose | --contains | --no-contains | --merged | --no-merged | --points-at)
                __gb_list=1
                case $1 in --contains | --no-contains | --merged | --no-merged | --points-at) [ $# -gt 1 ] && shift ;; esac
                ;;
            -*) ;;
            *) __gb_names="$__gb_names $(shim__q "$1")" ;;
        esac
        shift
    done
    [ "$__gb_list" = 1 ] && [ "$__gb_mut" = 0 ] && return 0
    eval "set -- $__gb_names"
    if [ $# -eq 0 ]; then
        # No names: a listing, or an edit of the current branch.
        [ "$__gb_mut" = 0 ] && return 0
        __gb_curb=$(shim__git_run symbolic-ref -q --short HEAD 2>/dev/null) || return 0
        set -- "$__gb_curb"
    fi
    case $__gb_mut in
        0 | 1) set -- "$1" ;;
        3) ;;
        2)
            if [ $# -eq 1 ]; then
                __gb_curb=$(shim__git_run symbolic-ref -q --short HEAD 2>/dev/null) && set -- "$__gb_curb" "$1"
            else
                set -- "$1" "$2"
            fi
            ;;
    esac
    for __gb_n in "$@"; do
        if shim__git_branch_protected "$__gb_n"; then
            shim__git_deny branch "branch $__gb_n is main, a patch/* delivery branch, or another lane's branch" \
                "change only your own lane branch ${TILLR_LANE_BRANCH:-}; the loop moves the trunk and delivery branches" "$__gb_n"
            return
        fi
    done
    return 0
}

shim__git_judge_force_branch() { # checkout -B / switch -C
    __gf_flag=$1
    shift
    while [ $# -gt 0 ]; do
        case $1 in
            $__gf_flag | --force-create)
                if [ $# -gt 1 ] && shim__git_branch_protected "$2"; then
                    shim__git_deny branch "$__gf_flag $2 resets main, a patch/* delivery branch, or another lane's branch" \
                        "change only your own lane branch ${TILLR_LANE_BRANCH:-}" "$2"
                    return
                fi
                ;;
        esac
        shift
    done
    return 0
}

shim__git_judge_reset() {
    shim__git_current_protected || return 0
    __gr_flag=0
    __gr_end=0
    for __gr_a in "$@"; do
        [ "$__gr_end" = 1 ] && continue
        case $__gr_a in
            --) __gr_end=1 ;;
            --soft | --mixed | --hard | --merge | --keep) __gr_flag=1 ;;
            -*) ;;
            *) shim__git_run rev-parse --verify -q "$__gr_a^{commit}" >/dev/null 2>&1 && __gr_flag=1 ;;
        esac
    done
    if [ "$__gr_flag" = 1 ]; then
        shim__git_deny reset "reset would move the checked-out main, patch/* or another lane's branch of the live repository" \
            "reset only your own lane branch ${TILLR_LANE_BRANCH:-}" "reset"
        return
    fi
    return 0
}

shim__git_judge_worktree() {
    __gw_act=
    __gw_paths=
    for __gw_a in "$@"; do
        case $__gw_a in
            -*) ;;
            *)
                if [ -z "$__gw_act" ]; then
                    __gw_act=$__gw_a
                else
                    __gw_paths="$__gw_paths $(shim__q "$__gw_a")"
                fi
                ;;
        esac
    done
    case $__gw_act in
        list | '') return 0 ;;
        prune)
            shim__git_deny worktree "worktree prune drops records of every worktree of the live repository" \
                "remove only worktrees you made under \$TILLR_SCRATCH_DIR, with git worktree remove <path>" "prune"
            return
            ;;
        add | remove | move | unlock | lock | repair) ;;
        *) return 0 ;;
    esac
    eval "set -- $__gw_paths"
    if [ $# -eq 0 ]; then
        shim__git_deny worktree "worktree $__gw_act without a path addresses every worktree of the live repository" \
            "name a worktree under \$TILLR_SCRATCH_DIR" "$__gw_act"
        return
    fi
    __gw_n=0
    for __gw_p in "$@"; do
        __gw_n=$((__gw_n + 1))
        # add <path> [<commit-ish>]: only the first operand is a path.
        [ "$__gw_act" = add ] && [ "$__gw_n" -gt 1 ] && break
        __gw_phys=$(shim_phys "$__gw_p")
        if ! shim_within "$__gw_phys" "${TILLR_SCRATCH_DIR:-}"; then
            shim__git_deny worktree "worktree $__gw_act of $__gw_phys is outside this run's scratch directory" \
                "make and remove worktrees only under \$TILLR_SCRATCH_DIR (\${TILLR_SCRATCH_DIR:-the run scratch})" "$__gw_phys"
            return
        fi
    done
    return 0
}

# shim__git_rebase_floor: sets __gx_floor to the lane's effective base: effective_base_sha from
# rebased-base.json in the run's durable directory when present, else TILLR_GOAL_BASE.
shim__git_rebase_floor() {
    __gx_floor=
    if [ -n "${TILLR_SCRATCH_DIR:-}" ] && [ -r "$TILLR_SCRATCH_DIR/rebased-base.json" ]; then
        __gx_floor=$(sed -n 's/.*"effective_base_sha"[[:space:]]*:[[:space:]]*"\([0-9a-fA-F]*\)".*/\1/p' \
            "$TILLR_SCRATCH_DIR/rebased-base.json" 2>/dev/null | head -n 1)
    fi
    [ -n "$__gx_floor" ] || __gx_floor=${TILLR_GOAL_BASE:-}
}

# shim__git_rebase_operand_ok <rev>: a commit inside <floor>..HEAD (floor <= rev <= HEAD), named by
# something other than a protected branch or refs/tillr/*.
shim__git_rebase_operand_ok() {
    case $1 in
        HEAD) return 0 ;;
        refs/tillr/* | main | patch/* | refs/heads/main | refs/heads/patch/* | */main | */patch/*) return 1 ;;
    esac
    shim__git_ref_protected "$1" && return 1
    __gx_sha=$(shim__git_run rev-parse --verify -q "$1^{commit}" 2>/dev/null) || return 1
    shim__git_run merge-base --is-ancestor "$__gx_floor" "$__gx_sha" 2>/dev/null || return 1
    shim__git_run merge-base --is-ancestor "$__gx_sha" HEAD 2>/dev/null || return 1
    return 0
}

# shim__git_judge_rebase <args...>: a lane may rebase only its own commits, never onto the trunk.
shim__git_judge_rebase() {
    __gx_onto= __gx_up= __gx_br= __gx_n=0 __gx_root=0
    for __gx_a in "$@"; do
        case $__gx_a in
            --abort | --continue | --skip | --quit | --edit-todo | --show-current-patch) return 0 ;;
        esac
    done
    shim__git_current_protected && {
        shim__git_deny rebase "rebase would rewrite the checked-out main, patch/* or another lane's branch of the live repository" \
            "rebase only your own lane branch ${TILLR_LANE_BRANCH:-}" "rebase"
        return
    }
    __gx_want=
    for __gx_a in "$@"; do
        if [ -n "$__gx_want" ]; then
            [ "$__gx_want" = onto ] && __gx_onto=$__gx_a
            __gx_want=
            continue
        fi
        case $__gx_a in
            --root) __gx_root=1 ;;
            --onto) __gx_want=onto ;;
            --onto=*) __gx_onto=${__gx_a#--onto=} ;;
            -x | --exec | -s | --strategy | -X | --strategy-option) __gx_want=skip ;;
            -*) ;;
            *)
                __gx_n=$((__gx_n + 1))
                case $__gx_n in 1) __gx_up=$__gx_a ;; 2) __gx_br=$__gx_a ;; *) __gx_br="$__gx_br $__gx_a" ;; esac
                ;;
        esac
    done
    __gx_remedy="rebasing onto main leaves the recorded base stale; commit on your lane branch and call land (the loop merges onto main), or use rebase_trunk / tillr-run lane-rebase when your harness offers it; a git init fixture under \$TMPDIR is unrestricted"
    if [ "$__gx_root" = 1 ]; then
        shim__git_deny rebase "git rebase --root rewrites history below the lane's base" "$__gx_remedy" "--root"
        return
    fi
    shim__git_rebase_floor
    if [ -z "$__gx_floor" ]; then
        shim__git_deny rebase "the lane's base commit is unknown, so a rebase target cannot be checked against <base>..HEAD" "$__gx_remedy" "rebase"
        return
    fi
    if [ -n "$__gx_br" ]; then
        __gx_cur=$(shim__git_run symbolic-ref -q --short HEAD 2>/dev/null) || __gx_cur=
        if [ "$__gx_br" != HEAD ] && [ "$__gx_br" != "$__gx_cur" ]; then
            shim__git_deny rebase "git rebase names another branch ($__gx_br) to check out and rewrite" \
                "rebase only your own lane branch ${TILLR_LANE_BRANCH:-}" "$__gx_br"
            return
        fi
    fi
    if [ -z "$__gx_up" ] && [ -z "$__gx_onto" ]; then
        __gx_up=$(shim__git_run rev-parse --abbrev-ref -q '@{upstream}' 2>/dev/null) || __gx_up=
        [ -n "$__gx_up" ] || return 0
    fi
    for __gx_t in "$__gx_up" "$__gx_onto"; do
        [ -n "$__gx_t" ] || continue
        if ! shim__git_rebase_operand_ok "$__gx_t"; then
            shim__git_deny rebase "$__gx_t is not a commit inside the lane's <base>..HEAD range (base $__gx_floor)" "$__gx_remedy" "$__gx_t"
            return
        fi
    done
    return 0
}

# shim__git_local_dest <remote-or-path>: the physical common dir of a local push destination.
shim__git_local_dest() {
    __gl_d=$1
    case $__gl_d in
        file://*) __gl_d=${__gl_d#file://} ;;
        /* | ./* | ../* | '~'* | .) ;;
        *)
            __gl_url=$(shim__git_run remote get-url "$__gl_d" 2>/dev/null) || return 1
            __gl_d=${__gl_url#file://}
            case $__gl_d in /* | ./* | ../*) ;; *) return 1 ;; esac
            ;;
    esac
    shim__git_common_of "$__gl_d"
}

# shim__git_judge <sub args...>: sets SHIM_RULE/SHIM_WHY/SHIM_REMEDY/SHIM_HIT and returns 1 to refuse.
shim__git_judge() {
    case $__gsub in
        update-ref) shim__git_judge_update_ref "$@" ;;
        branch) shim__git_judge_branch "$@" ;;
        checkout) shim__git_judge_force_branch -B "$@" ;;
        switch) shim__git_judge_force_branch -C "$@" ;;
        reset) shim__git_judge_reset "$@" ;;
        worktree) shim__git_judge_worktree "$@" ;;
        rebase) shim__git_judge_rebase "$@" ;;
        pull)
            shim__git_deny pull "git pull moves the live repository's checked-out branch from another ref" \
                "fetch is not needed in a lane: your branch already holds the trunk you were staged on; rebase onto what the loop gives you" "pull"
            ;;
        receive-pack)
            shim__git_deny receive-pack "receive-pack writes refs into the live repository" \
                "only the loop lands commits onto the trunk" "receive-pack"
            ;;
        gc | repack | prune | pack-refs)
            shim__git_deny maintenance "git $__gsub rewrites the live repository's object and ref storage under every lane" \
                "leave maintenance to the owner; run it in a git init fixture if you are testing it" "$__gsub"
            ;;
        fetch)
            for __gj_a in "$@"; do
                case $__gj_a in
                    --update-head-ok)
                        shim__git_deny fetch-update-head "fetch --update-head-ok overwrites the checked-out branch's head in the live repository" \
                            "fetch without --update-head-ok into refs outside the checked-out branches" "--update-head-ok"
                        return
                        ;;
                esac
            done
            return 0
            ;;
        push)
            shim__git_deny push "git push from or to the live repository moves shared refs" \
                "only the loop delivers commits; commit on your lane branch and call land" "push"
            ;;
    esac
}

# shim__git_dest_live <push/receive-pack args...>: does the first non-option operand name the live repository?
shim__git_dest_live() {
    for __gm_a in "$@"; do
        case $__gm_a in -*) continue ;; esac
        if [ "$__gsub" = receive-pack ]; then
            __gm_dest=$(shim__git_common_of "$__gm_a") || __gm_dest=
        else
            __gm_dest=$(shim__git_local_dest "$__gm_a") || __gm_dest=
        fi
        [ -n "$__gm_dest" ] && [ "$__gm_dest" = "$TILLR_REPO_COMMON_DIR" ]
        return
    done
    return 1
}

shim__git_step_label() {
    if [ -n "${TILLR_NODE_ID:-}" ]; then
        printf 'step %s' "$TILLR_NODE_ID"
    elif [ -n "${TILLR_SEAT:-}" ]; then
        printf 'read-only step (seat %s)' "$TILLR_SEAT"
    else
        printf 'read-only step'
    fi
}

shim__git_ro_deny() {
    SHIM_RULE=read-only
    SHIM_WHY="$(shim__git_step_label) has read_only access (git $__gsub is forbidden in the lane worktree)"
    SHIM_REMEDY="write outputs only under \$TILLR_OUTPUTS_DIR or \$TILLR_SCRATCH_DIR and answer without editing or committing in the lane worktree"
    SHIM_HIT=${1:-$__gsub}
    return 1
}

shim__git_judge_read_only() {
    case $__gsub in
        clone)
            for __gcl_a in "$@"; do
                case $__gcl_a in
                    -h | --help) return 0 ;;
                esac
            done
            __gcl_target=$(shim__git_clone_target "$@")
            if [ -n "$__gcl_target" ] && ! shim__git_path_live "$__gcl_target"; then
                if { [ -n "${TILLR_SCRATCH_DIR:-}" ] && shim_within "$__gcl_target" "$(shim__git_resolve_target "$TILLR_SCRATCH_DIR" "")"; } ||
                    { [ -n "${TMPDIR:-}" ] && shim_within "$__gcl_target" "$(shim__git_resolve_target "$TMPDIR" "")"; }; then
                    return 0
                fi
            fi
            shim__git_ro_deny "clone"
            return
            ;;
        status | log | show | diff | rev-parse | rev-list | cat-file | ls-files | ls-tree | merge-base | describe | shortlog | blame | grep | for-each-ref | show-ref | name-rev | check-ignore | check-attr | count-objects | fsck | verify-commit | verify-tag | version | help)
            return 0
            ;;
        hash-object)
            for __gho_a in "$@"; do
                case $__gho_a in
                    --) break ;;
                    -w | -w?* | -[!-]*w*) shim__git_ro_deny "hash-object -w"; return ;;
                esac
            done
            return 0
            ;;
        archive)
            for __ga_a in "$@"; do
                case $__ga_a in
                    --) break ;;
                    -o | -o?* | --output | --output=*)
                        shim__git_ro_deny "archive -o"
                        return
                        ;;
                esac
            done
            return 0
            ;;
        config)
            __gr_ro=0
            for __gr_a in "$@"; do
                case $__gr_a in
                    -h | --help) return 0 ;;
                    --add | --replace-all | --unset | --unset-all | --rename-section | --remove-section | --edit | -e)
                        shim__git_ro_deny "config $1"
                        return
                        ;;
                    -l | --list | --get | --get-all | --get-regexp) __gr_ro=1 ;;
                esac
            done
            [ "$__gr_ro" = 1 ] && return 0
            shim__git_ro_deny "config"
            return
            ;;
        branch)
            __gb_ro=0 __gb_pos=0
            for __gb_a in "$@"; do
                case $__gb_a in
                    -h | --help) return 0 ;;
                    -d | -D | -m | -M | -c | -C | --delete | --move | --copy | --set-upstream-to | --set-upstream-to=* | --unset-upstream | --edit-description | -f | --force | -u)
                        shim__git_ro_deny "branch"
                        return
                        ;;
                    -l | --list | --show-current | --contains | --no-contains | --merged | --no-merged | -a | --all | -r | --remotes)
                        __gb_ro=1
                        ;;
                    -*) ;;
                    *) __gb_pos=$((__gb_pos + 1)) ;;
                esac
            done
            if [ "$__gb_pos" -gt 0 ] && [ "$__gb_ro" != 1 ]; then
                shim__git_ro_deny "branch"
                return
            fi
            return 0
            ;;
        tag)
            for __gt_a in "$@"; do
                case $__gt_a in
                    -h | --help | -l | --list | -v | --verify | -n*) ;;
                    *) shim__git_ro_deny "tag"; return ;;
                esac
            done
            return 0
            ;;
        worktree)
            __gwt_sub=
            for __gwt_a in "$@"; do
                case $__gwt_a in
                    -h | --help) return 0 ;;
                    -*) ;;
                    *) __gwt_sub=$__gwt_a; break ;;
                esac
            done
            [ "$__gwt_sub" = list ] && return 0
            shim__git_ro_deny "worktree"
            return
            ;;
        remote)
            __grm_sub=
            for __grm_a in "$@"; do
                case $__grm_a in
                    -h | --help | -v | --verbose) ;;
                    -*) ;;
                    *) __grm_sub=$__grm_a; break ;;
                esac
            done
            case $__grm_sub in
                '' | show | get-url) return 0 ;;
                *) shim__git_ro_deny "remote"; return ;;
            esac
            ;;
        bundle)
            __gbnd_sub=
            for __gbnd_a in "$@"; do
                case $__gbnd_a in
                    -h | --help) return 0 ;;
                    -*) ;;
                    *) __gbnd_sub=$__gbnd_a; break ;;
                esac
            done
            case $__gbnd_sub in
                list-heads | verify) return 0 ;;
                *) shim__git_ro_deny "bundle"; return ;;
            esac
            ;;
        *)
            shim__git_ro_deny "$__gsub"
            return
            ;;
    esac
}

shim__git_path_live() {
    shim_within "$1" "${TILLR_TARGET_DIR:-}" ||
        shim_within "$1" "${TILLR_REPO_ROOT:-}" ||
        shim_within "$1" "${TILLR_REPO_COMMON_DIR:-}"
}

shim__git_effective_cwd() {
    __ge_dir=$(pwd -P)
    eval "set -- $__gq"
    while [ $# -gt 0 ]; do
        case $1 in
            -C)
                [ $# -ge 2 ] || break
                case $2 in
                    /*) __ge_dir=$(shim_phys "$2" 1) ;;
                    *) __ge_dir=$(shim_phys "$__ge_dir/$2" 1) ;;
                esac
                shift 2
                ;;
            -C*)
                __ge_v=${1#-C}
                case $__ge_v in
                    /*) __ge_dir=$(shim_phys "$__ge_v" 1) ;;
                    *) __ge_dir=$(shim_phys "$__ge_dir/$__ge_v" 1) ;;
                esac
                shift
                ;;
            -c | --git-dir | --work-tree | --namespace | --super-prefix | --config-env)
                [ $# -ge 2 ] && shift 2 || break
                ;;
            *)
                shift
                ;;
        esac
    done
    printf '%s\n' "$__ge_dir"
}

shim__git_explicit_git_dir() {
    __ggd_val=
    eval "set -- $__gq"
    while [ $# -gt 0 ]; do
        case $1 in
            --git-dir)
                [ $# -ge 2 ] || break
                __ggd_val=$2
                shift 2
                ;;
            --git-dir=*)
                __ggd_val=${1#--git-dir=}
                shift
                ;;
            -C | -c | --work-tree | --namespace | --super-prefix | --config-env)
                [ $# -ge 2 ] && shift 2 || break
                ;;
            *)
                shift
                ;;
        esac
    done
    if [ -n "$__ggd_val" ]; then
        printf '%s\n' "$__ggd_val"
    elif [ -n "${GIT_DIR:-}" ]; then
        printf '%s\n' "$GIT_DIR"
    fi
}

shim__git_resolve_target() {
    if [ -z "${2:-}" ]; then
        printf '%s\n' "$1"
        return 0
    fi
    case $2 in
        /*) shim_phys "$2" 1 ;;
        *) shim_phys "$1/$2" 1 ;;
    esac
}

shim__git_init_target() {
    __gi_dir= __gi_skip=0 __gi_end=0
    for __gi_a in "$@"; do
        if [ "$__gi_skip" = 1 ]; then
            __gi_skip=0
            continue
        fi
        if [ "$__gi_end" = 0 ]; then
            case $__gi_a in
                --)
                    __gi_end=1
                    continue
                    ;;
                -b | --initial-branch | --template | --separate-git-dir | --object-format | --ref-format)
                    __gi_skip=1
                    continue
                    ;;
                -*)
                    continue
                    ;;
            esac
        fi
        __gi_dir=$__gi_a
    done
    __gi_base=$(shim__git_effective_cwd)
    if [ -z "$__gi_dir" ]; then
        __gi_gd=$(shim__git_explicit_git_dir)
        [ -n "$__gi_gd" ] && __gi_dir=$__gi_gd
    fi
    shim__git_resolve_target "$__gi_base" "$__gi_dir"
}

shim__git_clone_target() {
    __gcl_pos=0 __gcl_dir= __gcl_skip=0 __gcl_end=0
    for __gcl_a in "$@"; do
        if [ "$__gcl_skip" = 1 ]; then
            __gcl_skip=0
            continue
        fi
        if [ "$__gcl_end" = 0 ]; then
            case $__gcl_a in
                --)
                    __gcl_end=1
                    continue
                    ;;
                -j | --jobs | --template | --reference | --reference-if-able | \
                    -o | --origin | -b | --branch | --revision | -u | --upload-pack | \
                    --depth | --shallow-since | --shallow-exclude | --separate-git-dir | \
                    --ref-format | -c | --config | --server-option | --filter | --bundle-uri)
                    __gcl_skip=1
                    continue
                    ;;
                -*)
                    continue
                    ;;
            esac
        fi
        __gcl_pos=$((__gcl_pos + 1))
        if [ "$__gcl_pos" = 2 ]; then
            __gcl_dir=$__gcl_a
            break
        fi
    done
    __gcl_base=$(shim__git_effective_cwd)
    shim__git_resolve_target "$__gcl_base" "$__gcl_dir"
}

shim__git_init_outside() {
    __gi_phys=$(shim__git_init_target "$@")
    ! shim__git_path_live "$__gi_phys"
}

shim__git_check_hooks() {
    shim__git_scan "$@"
    __ghk_plumbing=
    case $__gsub in init | clone) __ghk_plumbing=1 ;; esac
    __ghk_expect_c=0
    __ghk_sub=
    __ghk_end=0
    __ghk_cfg_ro=0
    for __ghk_a in "$@"; do
        if [ "$__ghk_expect_c" = 1 ]; then
            __ghk_expect_c=0
            __ghk_low=$(printf '%s' "$__ghk_a" | tr 'A-Z' 'a-z')
            case $__ghk_low in
                core.hookspath=/dev/null)
                    [ "$__ghk_plumbing" = 1 ] && continue
                    ;;
            esac
            case $__ghk_low in
                core.hookspath=* | core.hookspath)
                    shim_refuse git hooks-bypass "core.hooksPath cannot be overridden in lane runs" \
                        "use the repository's configured hooks without core.hooksPath." "core.hooksPath" "$@"
                    ;;
            esac
            continue
        fi
        if [ "$__ghk_end" = 1 ]; then
            continue
        fi
        case $__ghk_a in
            --) __ghk_end=1; continue ;;
            -c)
                if [ -z "$__ghk_sub" ]; then
                    __ghk_expect_c=1
                    continue
                fi
                ;;
            -c*)
                if [ -z "$__ghk_sub" ]; then
                    __ghk_low=$(printf '%s' "${__ghk_a#-c}" | tr 'A-Z' 'a-z')
                    case $__ghk_low in
                        core.hookspath=/dev/null)
                            [ "$__ghk_plumbing" = 1 ] && continue
                            ;;
                    esac
                    case $__ghk_low in
                        core.hookspath=* | core.hookspath)
                            shim_refuse git hooks-bypass "core.hooksPath cannot be overridden in lane runs" \
                                "use the repository's configured hooks without core.hooksPath." "core.hooksPath" "$@"
                            ;;
                    esac
                    continue
                fi
                ;;
            -C | --git-dir | --work-tree | --namespace | --super-prefix | --config-env)
                if [ -z "$__ghk_sub" ]; then
                    __ghk_expect_c=2
                    continue
                fi
                ;;
            --no-verify)
                shim_refuse git no-verify "--no-verify is forbidden in lane runs" \
                    "fix the hook failure instead of skipping verification with --no-verify." "--no-verify" "$@"
                ;;
        esac
        if [ "$__ghk_expect_c" = 2 ]; then
            __ghk_expect_c=0
            continue
        fi
        if [ -z "$__ghk_sub" ]; then
            case $__ghk_a in
                -*) ;;
                *) __ghk_sub=$__ghk_a ;;
            esac
            continue
        fi
        case $__ghk_sub in
            commit)
                case $__ghk_a in
                    -n)
                        shim_refuse git no-verify "git commit -n (--no-verify) is forbidden in lane runs" \
                            "fix the hook failure instead of skipping verification." "--no-verify" "$@"
                        ;;
                esac
                ;;
            config)
                case $__ghk_a in
                    --get | --get-all | --get-regexp | --get-urlmatch | --list | -l | --show-origin | --show-scope)
                        __ghk_cfg_ro=1
                        ;;
                    *)
                        __ghk_low=$(printf '%s' "$__ghk_a" | tr 'A-Z' 'a-z')
                        case $__ghk_low in
                            core.hookspath | core.hookspath=*)
                                [ "$__ghk_cfg_ro" = 1 ] || shim_refuse git hooks-bypass "git config core.hooksPath is forbidden in lane runs" \
                                    "use the repository's configured hooks without core.hooksPath." "core.hooksPath" "$@"
                                ;;
                        esac
                        ;;
                esac
                ;;
        esac
    done
}

shim__git_check_mechanic() {
    [ "${TILLR_SEAT:-}" = mechanic ] || return 0
    shim__git_scan "$@"
    case $__gsub in
        push)
            shim_refuse git mechanic-publish "git push is forbidden on the mechanic seat" \
                "commit to the lane branch; only the drain push controller publishes refs/tillr/green." "push" "$@"
            ;;
        remote)
            __gmr_sub=
            eval "for __gmr_a in $__grest; do
                case \$__gmr_a in
                    -h|--help|-v|--verbose) ;;
                    -*) ;;
                    *) __gmr_sub=\$__gmr_a; break ;;
                esac
            done"
            case $__gmr_sub in
                '' | show | get-url) ;;
                *)
                    shim_refuse git mechanic-publish "git remote $__gmr_sub is forbidden on the mechanic seat" \
                        "do not mutate git remotes from the mechanic seat." "remote $__gmr_sub" "$@"
                    ;;
            esac
            ;;
        update-ref | symbolic-ref)
            shim_refuse git mechanic-history "git $__gsub is forbidden on the mechanic seat" \
                "do not rewrite git refs directly from the mechanic seat." "$__gsub" "$@"
            ;;
    esac
}

# shim__git_unscoped_fixture: with no live repository known (TILLR_REPO_COMMON_DIR unset), does the
# invocation run in a fixture repository under $TMPDIR? Its effective cwd (after -C) and any git
# directory it names (--git-dir or GIT_DIR) must sit there and outside the lane's own paths.
shim__git_unscoped_fixture() {
    [ -n "${TMPDIR:-}" ] || return 1
    __guf_tmp=$(shim_phys "$TMPDIR" 1) || return 1
    __guf_cwd=$(shim__git_effective_cwd)
    __guf_gd=${GIT_DIR:-}
    eval "set -- $__gq"
    while [ $# -gt 0 ]; do
        case $1 in
            --git-dir)
                [ $# -ge 2 ] || break
                __guf_gd=$2
                shift 2
                ;;
            --git-dir=*)
                __guf_gd=${1#--git-dir=}
                shift
                ;;
            *) shift ;;
        esac
    done
    shim__git_path_live "$__guf_cwd" && return 1
    if [ -n "$__guf_gd" ]; then
        __guf_gd=$(shim_phys "$__guf_gd" 1) || return 1
        shim_within "$__guf_gd" "$__guf_tmp" || return 1
    fi
    shim_within "$__guf_cwd" "$__guf_tmp"
}

# shim__git_hooks_scope <args...>: succeeds when the hooks-bypass rules apply to this invocation:
# no live repository is known (TILLR_REPO_COMMON_DIR unset), or the command addresses the live
# repository or worktree. An ephemeral repository elsewhere (a fixture under $TMPDIR) is exempt, and
# a read-only ls-remote bypasses nothing.
shim__git_hooks_scope() {
    # Probe the repository only when an argument could trip a rule; plain commands never need it.
    __ghs_hit=0
    for __ghs_a in "$@"; do
        case $(printf '%s' "$__ghs_a" | tr 'A-Z' 'a-z') in
            *hookspath* | --no-verify | -n) __ghs_hit=1 ;;
        esac
    done
    [ "$__ghs_hit" = 1 ] || return 1
    shim__git_scan "$@"
    [ "$__gsub" = ls-remote ] && return 1
    if [ -z "${TILLR_REPO_COMMON_DIR:-}" ]; then
        if shim__git_unscoped_fixture; then
            return 1
        fi
        return 0
    fi
    __greal=$(shim_resolve git) || return 0
    case $__gsub in
        init)
            __ghs_target=$(eval "shim__git_init_target $__grest")
            shim__git_path_live "$__ghs_target"
            return $?
            ;;
        clone)
            __ghs_target=$(eval "shim__git_clone_target $__grest")
            shim__git_path_live "$__ghs_target"
            return $?
            ;;
    esac
    __gcommon=$(shim__git_common_of "") || __gcommon=
    [ -n "$__gcommon" ] && [ "$__gcommon" = "$TILLR_REPO_COMMON_DIR" ] && return 0
    if [ "$__gsub" = push ] || [ "$__gsub" = receive-pack ]; then
        eval "shim__git_dest_live $__grest" && return 0
    fi
    return 1
}

shim_main_git() {
    if shim__git_hooks_scope "$@"; then
        shim__git_check_hooks "$@"
    fi
    shim__git_check_mechanic "$@"
    if [ "${TILLR_ACCESS:-}" = read_only ]; then
        [ -n "${TILLR_REPO_COMMON_DIR:-}" ] || shim_forward git "$@"
        shim__git_scan "$@"
        [ -n "$__gsub" ] || shim_forward git "$@"
        __greal=$(shim_resolve git) || shim_forward git "$@"
        __glive=0
        __gcommon=$(shim__git_common_of "") || __gcommon=
        [ -n "$__gcommon" ] && [ "$__gcommon" = "$TILLR_REPO_COMMON_DIR" ] && __glive=1
        if [ "$__gsub" = init ] && eval "shim__git_init_outside $__grest"; then
            __glive=0
        fi
        if [ "$__glive" = 0 ] && { [ "$__gsub" = push ] || [ "$__gsub" = receive-pack ]; }; then
            eval "shim__git_dest_live $__grest" && __glive=1
        fi
        [ "$__glive" = 1 ] || shim_forward git "$@"
        eval "shim__git_judge_read_only $__grest" && shim_forward git "$@"
        shim_refuse git "$SHIM_RULE" "$SHIM_WHY" "$SHIM_REMEDY" "$SHIM_HIT" "$@"
    fi
    [ -n "${TILLR_REPO_COMMON_DIR:-}" ] || shim_forward git "$@"
    shim__git_scan "$@"
    if ! shim__git_primary_mutation "$__gsub"; then
        case $__gsub in
            branch | worktree | receive-pack | gc | repack | prune | pack-refs | fetch | push)
                [ "${TILLR_GIT_LANDING:-}" = 1 ] || shim_forward git "$@"
                ;;
            *) shim_forward git "$@" ;;
        esac
    fi
    __greal=$(shim_resolve git) || shim_forward git "$@"
    __glive=0
    __gcommon=$(shim__git_common_of "") || __gcommon=
    [ -n "$__gcommon" ] && [ "$__gcommon" = "$TILLR_REPO_COMMON_DIR" ] && __glive=1
    if [ "$__glive" = 0 ] && { [ "$__gsub" = push ] || [ "$__gsub" = receive-pack ]; }; then
        # A fixture pushing into the live repository by path (or by a remote that names it).
        eval "shim__git_dest_live $__grest" && __glive=1
    fi
    [ "$__glive" = 1 ] || shim_forward git "$@"
    if shim__git_primary_mutation "$__gsub" && shim__git_targets_primary_checkout; then
        shim_guard git primary-checkout \
            "git $__gsub targets the primary repository checkout outside the worker's lane worktree" \
            "run git $__gsub from the worker's lane worktree \$TILLR_TARGET_DIR, never from \$TILLR_REPO_ROOT" \
            "$TILLR_REPO_ROOT" "$@"
    fi
    [ "${TILLR_GIT_LANDING:-}" = 1 ] || shim_forward git "$@"
    eval "shim__git_judge $__grest" && shim_forward git "$@"
    shim_guard git "$SHIM_RULE" "$SHIM_WHY" "$SHIM_REMEDY" "$SHIM_HIT" "$@"
}
