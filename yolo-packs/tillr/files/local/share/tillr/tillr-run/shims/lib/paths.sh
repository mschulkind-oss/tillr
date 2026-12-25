# paths.sh — physical path resolution and the protected-path rules (D-LS6, D-LS7, D-SIP1).
# POSIX sh. Sourced after shim-lib.sh by the rm, mv, cp, ln, install, truncate and sqlite3 shims.
#
#   shim_phys <path> [follow]     the physical absolute path: the existing ancestor is resolved
#                                 with `cd -P` + `pwd -P`, the not-yet-existing tail is appended
#                                 and normalized. A final symlink is kept as the entry itself
#                                 unless follow=1 (a write through it lands on its target).
#   shim_protected_path <phys>    0 when the path, or something inside it, is shared state the
#                                 lane may not touch; sets SHIM_WHY.
#   shim_live_zone <phys>         0 when the path is inside live store or gate state (sqlite3).
#   shim_parse_operands <short> <long> args...
#                                 sets __ops (shell-quoted operands), __tdir (-t value) and
#                                 __flag_d; <short> is the option letters that take a value and
#                                 <long> the long options that do.

shim__q() {
    printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"
}

# shim_within <path> <dir>: is <path> <dir> or inside it?
shim_within() {
    [ -n "$2" ] || return 1
    [ "$2" = / ] && return 0
    [ "$1" = "$2" ] && return 0
    case $1 in "$2"/*) return 0 ;; esac
    return 1
}

shim_phys() {
    __ph_path=$1 __ph_follow=${2:-0}
    case $__ph_path in /*) ;; *) __ph_path=$(pwd -P)/$__ph_path ;; esac
    __ph_n=0
    while [ "$__ph_follow" = 1 ] && [ -L "$__ph_path" ] && [ "$__ph_n" -lt 20 ]; do
        __ph_t=$(readlink "$__ph_path") || break
        case $__ph_t in
            /*) __ph_path=$__ph_t ;;
            *) __ph_path=${__ph_path%/*}/$__ph_t ;;
        esac
        __ph_n=$((__ph_n + 1))
    done
    __ph_tail=
    __ph_cur=$__ph_path
    __ph_first=1
    while :; do
        while [ "${__ph_cur%/}" != "$__ph_cur" ]; do __ph_cur=${__ph_cur%/}; done
        if [ -z "$__ph_cur" ]; then
            __ph_base=/
            break
        fi
        if [ "$__ph_first" = 1 ] && [ "$__ph_follow" != 1 ] && [ -L "$__ph_cur" ]; then
            :
        elif [ -d "$__ph_cur" ]; then
            __ph_base=$(cd -P -- "$__ph_cur" 2>/dev/null && pwd -P) || __ph_base=$__ph_cur
            break
        fi
        __ph_first=0
        __ph_tail=${__ph_cur##*/}${__ph_tail:+/$__ph_tail}
        __ph_cur=${__ph_cur%/*}
    done
    # Normalize "." and ".." in the tail against the resolved base.
    __ph_out=$__ph_base
    __ph_ifs=$IFS
    IFS=/
    case $- in *f*) __ph_f=1 ;; *) __ph_f=0; set -f ;; esac
    for __ph_c in $__ph_tail; do
        case $__ph_c in
            '' | .) ;;
            ..) __ph_out=${__ph_out%/*}; [ -n "$__ph_out" ] || __ph_out=/ ;;
            *) [ "$__ph_out" = / ] && __ph_out=/$__ph_c || __ph_out=$__ph_out/$__ph_c ;;
        esac
    done
    [ "$__ph_f" = 1 ] || set +f
    IFS=$__ph_ifs
    printf '%s\n' "$__ph_out"
}

# shim__in_allowed <phys>: the run's own scratch, output, shared Tier-2 caches and (inside a writable lane) target directories.
shim__in_allowed() {
    shim_within "$1" "${TILLR_SCRATCH_DIR:-}" && return 0
    shim_within "$1" "${TILLR_OUTPUT_DIR:-}" && return 0
    if [ -n "${TILLR_LANE_ROOT:-}" ]; then
        shim_within "$1" "$TILLR_LANE_ROOT/.caches" && return 0
    fi
    if [ "${TILLR_ACCESS:-}" != read_only ] && [ -n "${TILLR_TARGET_DIR:-}" ] && [ "${TILLR_TARGET_DIR}" != "${TILLR_REPO_ROOT:-}" ]; then
        shim_within "$1" "$TILLR_TARGET_DIR" && return 0
    fi
    return 1
}

# shim__in_spill <phys>: the lane worker's active per-run spill TMPDIR, <repo>/.yolo/durable/tillr-tmp/spill-*
# (created by tillr-run when /tmp is short), so run-pi probe cleanup inside it succeeds. The path is
# pinned read-only in config.env as TILLR_SPILL_TMPDIR (empty when the run has no spill) and is never
# read from the worker's TMPDIR; its parent must be exactly the spill root.
shim__in_spill() {
    [ -n "${TILLR_REPO_ROOT:-}" ] && [ -n "${TILLR_SPILL_TMPDIR:-}" ] || return 1
    __sp_tmp=$(shim_phys "$TILLR_SPILL_TMPDIR") || return 1
    __sp_root=$(shim_phys "$TILLR_REPO_ROOT") || return 1
    [ "${__sp_tmp%/*}" = "$__sp_root/.yolo/durable/tillr-tmp" ] || return 1
    case ${__sp_tmp##*/} in spill-?*) ;; *) return 1 ;; esac
    shim_within "$1" "$__sp_tmp"
}

shim_protected_path() {
    __pp=$1
    SHIM_WHY=
    SHIM_REMEDY=
    __pp_cd=${TILLR_REPO_COMMON_DIR:-}
    __pp_repo=${TILLR_REPO_ROOT:-}
    __pp_target=${TILLR_TARGET_DIR:-}

    if [ -n "$__pp_cd" ]; then
        for __pp_x in "$__pp_cd/tillr-gate" "$__pp_cd/refs/tillr" "$__pp_cd/tillr-loop.lock" "$__pp_cd/hooks" "$__pp_cd/land.lock"; do
            if shim_within "$__pp" "$__pp_x" || shim_within "$__pp_x" "$__pp"; then
                SHIM_WHY="$__pp is, or contains, shared git state ($__pp_x)"
                return 0
            fi
        done
        case $__pp in
            "$__pp_cd"/land.lock*)
                SHIM_WHY="$__pp is a landing lock file"
                return 0
                ;;
        esac
        if shim_within "$__pp" "$__pp_cd/worktrees" || shim_within "$__pp_cd/worktrees" "$__pp"; then
            __pp_rel=${__pp#"$__pp_cd/worktrees"}
            __pp_name=${__pp_rel#/}
            __pp_name=${__pp_name%%/*}
            if [ -n "$__pp_name" ] && [ "$__pp" != "$__pp_cd/worktrees" ] && shim_within "$__pp" "$__pp_cd/worktrees/$__pp_name"; then
                __pp_gd=
                [ -r "$__pp_cd/worktrees/$__pp_name/gitdir" ] && IFS= read -r __pp_gd <"$__pp_cd/worktrees/$__pp_name/gitdir"
                __pp_wt=${__pp_gd%/.git}
                if [ -n "$__pp_wt" ] && shim_within "$__pp_wt" "${TILLR_SCRATCH_DIR:-}"; then
                    return 1
                fi
            fi
            SHIM_WHY="$__pp is, or contains, a git worktree record outside this run's scratch directory"
            return 0
        fi
    fi

    if shim__in_allowed "$__pp"; then
        return 1
    fi

    if shim__in_spill "$__pp"; then
        return 1
    fi

    # run-pi clears its own lane's scout-fallback marker, <lane item dir>/scout-fallback, before a run.
    if [ -n "${TILLR_LANE_ROOT:-}" ] && [ -n "$__pp_target" ] && shim_within "$__pp_target" "$TILLR_LANE_ROOT" && [ "$__pp_target" != "$TILLR_LANE_ROOT" ]; then
        __pp_item=${__pp_target#"$TILLR_LANE_ROOT"/}
        __pp_item=${__pp_item%%/*}
        [ "$__pp" = "$TILLR_LANE_ROOT/$__pp_item/scout-fallback" ] && return 1
    fi

    if [ "${TILLR_ACCESS:-}" = read_only ] && [ -n "$__pp_target" ] && shim_within "$__pp" "$__pp_target"; then
        if [ -n "${TILLR_NODE_ID:-}" ]; then
            SHIM_WHY="$__pp is in the lane worktree ($__pp_target), which is read_only for step $TILLR_NODE_ID"
        else
            SHIM_WHY="$__pp is in the lane worktree ($__pp_target), which is read_only"
        fi
        SHIM_REMEDY="write outputs only under \$TILLR_OUTPUTS_DIR or \$TILLR_SCRATCH_DIR and answer without editing the lane worktree"
        return 0
    fi

    if [ -n "$__pp_repo" ]; then
        __pp_t=$__pp_repo/.tillr
        if shim_within "$__pp" "$__pp_t" || shim_within "$__pp_t" "$__pp"; then
            if ! { [ "$__pp_target" != "$__pp_repo" ] && shim_within "$__pp" "$__pp_target"; }; then
                SHIM_WHY="$__pp is, or contains, the repository's .tillr directory ($__pp_t)"
                return 0
            fi
        fi
    fi

    if [ -n "${TILLR_LOOP_STORE:-}" ] && ! shim_within "$TILLR_LOOP_STORE" "${TILLR_SCRATCH_DIR:-}"; then
        if shim_within "$__pp" "$TILLR_LOOP_STORE" || shim_within "$TILLR_LOOP_STORE" "$__pp"; then
            SHIM_WHY="$__pp is, or contains, the live loop store ($TILLR_LOOP_STORE)"
            return 0
        fi
    fi

    if [ -n "${TILLR_LANE_ROOT:-}" ]; then
        if shim_within "$TILLR_LANE_ROOT" "$__pp"; then
            SHIM_WHY="$__pp is, or contains, the lane root ($TILLR_LANE_ROOT) and every sibling lane"
            return 0
        fi
        if shim_within "$__pp" "$TILLR_LANE_ROOT"; then
            __pp_own=
            if shim_within "$__pp_target" "$TILLR_LANE_ROOT" && [ "$__pp_target" != "$TILLR_LANE_ROOT" ]; then
                __pp_own=${__pp_target#"$TILLR_LANE_ROOT"/}
                __pp_own=${__pp_own%%/*}
            fi
            __pp_first=${__pp#"$TILLR_LANE_ROOT"/}
            __pp_first=${__pp_first%%/*}
            if [ "$__pp_first" != "$__pp_own" ]; then
                SHIM_WHY="$__pp belongs to another lane ($TILLR_LANE_ROOT/$__pp_first)"
                return 0
            fi
        fi
    fi

    if [ -n "$__pp_target" ] && [ "$__pp" != "$__pp_target" ] && shim_within "$__pp_target" "$__pp"; then
        SHIM_WHY="$__pp contains this run's target directory ($__pp_target)"
        return 0
    fi

    if [ -n "${TILLR_PROTECTED_PATHS:-}" ]; then
        __pp_ifs=$IFS
        IFS='
'
        case $- in *f*) __pp_f=1 ;; *) __pp_f=0; set -f ;; esac
        for __pp_p in $TILLR_PROTECTED_PATHS; do
            [ -n "$__pp_p" ] || continue
            if shim_within "$__pp" "$__pp_p" || shim_within "$__pp_p" "$__pp"; then
                [ "$__pp_f" = 1 ] || set +f
                IFS=$__pp_ifs
                SHIM_WHY="$__pp is, or contains, a shared path protected by lanes.protected_paths ([lanes] protected_paths in .tillr.toml: $__pp_p)"
                SHIM_REMEDY="write lane-built binaries and artifacts under \$TILLR_SCRATCH_DIR (for example \$TILLR_SCRATCH_DIR/bin prepended to PATH) or \$TILLR_TARGET_DIR instead of shared install paths; shared paths listed in .tillr.toml [lanes] protected_paths are off-limits to lane workers."
                return 0
            fi
        done
        [ "$__pp_f" = 1 ] || set +f
        IFS=$__pp_ifs
    fi

    if [ -n "$__pp_repo" ]; then
        if shim_within "$__pp" "$__pp_repo"; then
            if [ -n "$__pp_target" ] && shim_within "$__pp" "$__pp_target"; then
                return 1
            fi
            # D-LS14: a pi child's own output directory, reached through the agent's sessions symlink.
            if [ -n "${TILLR_CHILD_OUTPUT_DIR:-}" ] && shim_within "$__pp" "$TILLR_CHILD_OUTPUT_DIR"; then
                return 1
            fi
            SHIM_WHY="$__pp is in the repository root ($__pp_repo), outside this run's target directory"
            return 0
        fi
        if shim_within "$__pp_repo" "$__pp"; then
            SHIM_WHY="$__pp contains the repository root ($__pp_repo)"
            return 0
        fi
    fi
    return 1
}

# shim_live_zone <phys>: live store and gate state, which sqlite3 must not open.
shim_live_zone() {
    __lz=$1
    if [ -n "${TILLR_LOOP_STORE:-}" ] && shim_within "$__lz" "$TILLR_LOOP_STORE" && ! shim_within "$__lz" "${TILLR_SCRATCH_DIR:-}"; then
        return 0
    fi
    if [ -n "${TILLR_REPO_COMMON_DIR:-}" ] && shim_within "$__lz" "$TILLR_REPO_COMMON_DIR/tillr-gate"; then
        return 0
    fi
    if [ -n "${TILLR_REPO_ROOT:-}" ] && shim_within "$__lz" "$TILLR_REPO_ROOT/.tillr" && ! shim__in_allowed "$__lz"; then
        return 0
    fi
    return 1
}

shim_parse_operands() {
    __po_short=$1 __po_long=$2
    shift 2
    __ops= __tdir= __flag_d=0 __po_end=0
    while [ $# -gt 0 ]; do
        __po_a=$1
        shift
        if [ "$__po_end" = 1 ]; then
            __ops="$__ops $(shim__q "$__po_a")"
            continue
        fi
        case $__po_a in
            --) __po_end=1 ;;
            --target-directory=*) __tdir=${__po_a#*=} ;;
            --directory) __flag_d=1 ;;
            --*=*) ;;
            --*)
                case " $__po_long " in
                    *" $__po_a "*)
                        [ "$__po_a" = --target-directory ] && __tdir=${1:-}
                        [ $# -gt 0 ] && shift
                        ;;
                esac
                ;;
            -?*)
                __po_rest=${__po_a#-}
                while [ -n "$__po_rest" ]; do
                    __po_c=${__po_rest%"${__po_rest#?}"}
                    __po_rest=${__po_rest#?}
                    [ "$__po_c" = d ] && __flag_d=1
                    case $__po_short in
                        *"$__po_c"*)
                            if [ -n "$__po_rest" ]; then
                                [ "$__po_c" = t ] && __tdir=$__po_rest
                            else
                                [ "$__po_c" = t ] && __tdir=${1:-}
                                [ $# -gt 0 ] && shift
                            fi
                            break
                            ;;
                    esac
                done
                ;;
            *) __ops="$__ops $(shim__q "$__po_a")" ;;
        esac
    done
}

# shim__check_target <phys>: sets SHIM_HIT and returns 1 when the path is protected.
shim__check_target() {
    if shim_protected_path "$1"; then
        SHIM_HIT=$1
        return 1
    fi
    return 0
}

# shim__check_dest <path> <sources...>: the destination operand of cp, ln and install, and where a
# source lands when the destination is a directory.
shim__check_dest() {
    __cd_dest=$1
    shift
    __cd_p=$(shim_phys "$__cd_dest" 1)
    shim__check_target "$__cd_p" || return 1
    if [ -d "$__cd_dest" ] || [ -z "$__cd_dest" ]; then
        for __cd_s in "$@"; do
            __cd_base=${__cd_s%/}
            __cd_base=${__cd_base##*/}
            [ -n "$__cd_base" ] || continue
            shim__check_target "$(shim_phys "$__cd_dest/$__cd_base" 1)" || return 1
        done
    fi
    return 0
}

shim__paths_refuse() {
    # shim__paths_refuse <tool> "$@": called after a hit, with the original arguments.
    __pr_tool=$1
    shift
    if [ "${TILLR_ACCESS:-}" = read_only ] && [ -n "${TILLR_TARGET_DIR:-}" ] && shim_within "${SHIM_HIT:-}" "$TILLR_TARGET_DIR"; then
        __pr_remedy=${SHIM_REMEDY:-"write outputs only under \$TILLR_OUTPUTS_DIR or \$TILLR_SCRATCH_DIR and answer without editing the lane worktree"}
        shim_refuse "$__pr_tool" read-only "$SHIM_WHY" "$__pr_remedy" "$SHIM_HIT" "$@"
    fi
    __pr_remedy=${SHIM_REMEDY:-"work only inside \$TILLR_TARGET_DIR, \$TILLR_SCRATCH_DIR or \$TILLR_OUTPUT_DIR; shared repository, store and lane state belongs to the loop. Ask the whale to act, or set TILLR_SHIM_BYPASS_$(shim__upper "$__pr_tool")_PROTECTED_PATH to a one-sentence reason after this refusal."}
    shim_guard "$__pr_tool" protected-path "$SHIM_WHY" "$__pr_remedy" "$SHIM_HIT" "$@"
}

# shim__dest_check <check-sources:0|1> operands...: operands are the sources then the destination,
# or only sources when -t named the destination directory (__tdir).
shim__dest_check() {
    __dc_src=$1
    shift
    __dc_list= __dc_last= __dc_seen=0
    if [ -n "$__tdir" ]; then
        __dc_dest=$__tdir
        for __dc_a in "$@"; do __dc_list="$__dc_list $(shim__q "$__dc_a")"; done
    elif [ $# -eq 1 ]; then
        __dc_dest=.
        __dc_list=" $(shim__q "$1")"
    else
        for __dc_a in "$@"; do
            [ "$__dc_seen" = 1 ] && __dc_list="$__dc_list $(shim__q "$__dc_last")"
            __dc_last=$__dc_a __dc_seen=1
        done
        __dc_dest=$__dc_last
    fi
    if [ "$__dc_src" = 1 ]; then
        eval "set -- $__dc_list"
        for __dc_a in "$@"; do
            shim__check_target "$(shim_phys "$__dc_a")" || return 1
        done
    fi
    eval "shim__check_dest \"\$__dc_dest\" $__dc_list"
}

shim__rm_check() {
    __rc_end=0
    for __rc_a in "$@"; do
        if [ "$__rc_end" = 0 ]; then
            case $__rc_a in
                --) __rc_end=1; continue ;;
                -*) continue ;;
            esac
        fi
        shim__check_target "$(shim_phys "$__rc_a")" || return 1
    done
    return 0
}

shim__files_check() {
    for __fc_a in "$@"; do
        shim__check_target "$(shim_phys "$__fc_a" 1)" || return 1
    done
    return 0
}

shim_main_rm() {
    shim__rm_check "$@" || shim__paths_refuse rm "$@"
    shim_forward rm "$@"
}

shim_main_mv() {
    shim_parse_operands tS "--target-directory --suffix" "$@"
    eval "shim__dest_check 1 $__ops" || shim__paths_refuse mv "$@"
    shim_forward mv "$@"
}

shim_main_cp() {
    shim_parse_operands tS "--target-directory --suffix" "$@"
    eval "shim__dest_check 0 $__ops" || shim__paths_refuse cp "$@"
    shim_forward cp "$@"
}

shim_main_ln() {
    shim_parse_operands tS "--target-directory --suffix" "$@"
    eval "shim__dest_check 0 $__ops" || shim__paths_refuse ln "$@"
    shim_forward ln "$@"
}

shim_main_install() {
    shim_parse_operands tSmog "--target-directory --suffix --mode --owner --group" "$@"
    if [ "$__flag_d" = 1 ]; then
        eval "shim__files_check $__ops" || shim__paths_refuse install "$@"
    else
        eval "shim__dest_check 0 $__ops" || shim__paths_refuse install "$@"
    fi
    shim_forward install "$@"
}

shim_main_truncate() {
    shim_parse_operands sr "--size --reference" "$@"
    eval "shim__files_check $__ops" || shim__paths_refuse truncate "$@"
    shim_forward truncate "$@"
}
