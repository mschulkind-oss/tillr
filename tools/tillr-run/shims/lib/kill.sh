# kill.sh — process-signaling rules (D-LS4). POSIX sh.
#
# A process is this run's when /proc/<pid>/environ carries the run-constant TILLR_LANE_EXEC_ID
# (pinned in config.env) or the current call's TILLR_RUN_EXEC_ID, and the pid is not in the runner's
# own lineage (TILLR_RUNNER_LINEAGE). Nothing else may be signaled.

# shim__environ_has <pid> <KEY=value>
shim__environ_has() {
    __eh=$(tr '\0' '\n' <"/proc/$1/environ" 2>/dev/null) || return 1
    case "
$__eh
" in
        *"
$2
"*) return 0 ;;
    esac
    return 1
}

# shim__kill_ours <pid>: 0 = this run's, 1 = not provably this run's, 2 = no such process.
shim__kill_ours() {
    [ -d "/proc/$1" ] || return 2
    case " ${TILLR_RUNNER_LINEAGE:-} " in *" $1 "*) return 1 ;; esac
    if [ -n "${TILLR_LANE_EXEC_ID:-}" ] && shim__environ_has "$1" "TILLR_LANE_EXEC_ID=$TILLR_LANE_EXEC_ID"; then
        return 0
    fi
    if [ -n "${TILLR_RUN_EXEC_ID:-}" ] && shim__environ_has "$1" "TILLR_RUN_EXEC_ID=$TILLR_RUN_EXEC_ID"; then
        return 0
    fi
    return 1
}

# shim__kill_check_pgid <pgid>: sets SHIM_WHY; 0 only when the group exists and every member is ours.
shim__kill_check_pgid() {
    __kg_found=0
    for __kg_st in /proc/[0-9]*/stat; do
        [ -r "$__kg_st" ] || continue
        __kg_line=
        IFS= read -r __kg_line <"$__kg_st" 2>/dev/null || continue
        __kg_rest=${__kg_line##*) }
        # shellcheck disable=SC2086
        set -- $__kg_rest
        [ "${3:-x}" = "$__kg_pgid" ] || continue
        __kg_pid=${__kg_st#/proc/}
        __kg_pid=${__kg_pid%/stat}
        shim__kill_ours "$__kg_pid"
        case $? in
            0) __kg_found=1 ;;
            2) ;;
            *)
                SHIM_WHY="process group $__kg_pgid has a member (pid $__kg_pid) this run did not start"
                return 1
                ;;
        esac
    done
    if [ "$__kg_found" = 0 ]; then
        SHIM_WHY="process group $__kg_pgid has no live member that this run started"
        return 1
    fi
    return 0
}

# shim__kill_judge args...: 0 allowed, 1 refused with SHIM_WHY and SHIM_HIT set.
shim__kill_judge() {
    __kj_end=0 __kj_sig=0 __kj_first=1 __kj_n=0 __kj_first_tok=
    while [ $# -gt 0 ]; do
        __kj_a=$1
        shift
        [ "$__kj_first" = 1 ] && __kj_first_tok=$__kj_a
        __kj_first=0
        if [ "$__kj_end" = 1 ]; then
            __kj_t=$__kj_a
        else
            case $__kj_a in
                --) __kj_end=1; continue ;;
                -l | -L | -l* | -L* | --list | --table) return 0 ;;
                -s | -n | -q | --signal | --queue)
                    __kj_sig=1
                    [ $# -gt 0 ] && shift
                    continue
                    ;;
                -s* | -n* | --signal=* | -q* | --queue=*) __kj_sig=1; continue ;;
                -[0-9]*)
                    if [ "$__kj_sig" = 0 ]; then
                        __kj_sig=1
                        continue
                    fi
                    __kj_t=$__kj_a
                    ;;
                -[A-Za-z]*) __kj_sig=1; continue ;;
                *) __kj_t=$__kj_a ;;
            esac
        fi
        __kj_n=$((__kj_n + 1))
        case $__kj_t in
            %*) ;;
            0 | -0 | -1)
                SHIM_HIT=$__kj_t
                SHIM_WHY="kill $__kj_t signals every process the lane can reach"
                return 1
                ;;
            -[0-9]*)
                __kg_pgid=${__kj_t#-}
                SHIM_HIT=$__kj_t
                shim__kill_check_pgid || return 1
                ;;
            [0-9]*)
                SHIM_HIT=$__kj_t
                shim__kill_ours "$__kj_t"
                case $? in
                    0 | 2) ;;
                    *)
                        SHIM_WHY="pid $__kj_t is not a process this run started"
                        return 1
                        ;;
                esac
                ;;
        esac
    done
    if [ "$__kj_n" = 0 ] && [ "$__kj_first_tok" = -1 ]; then
        SHIM_HIT=-1
        SHIM_WHY="kill -1 signals every process the lane can reach"
        return 1
    fi
    return 0
}

shim_main_kill() {
    shim__kill_judge "$@" && shim_forward kill "$@"
    shim_refuse kill outside-process "$SHIM_WHY" \
        "signal only a pid or process group this run started (kill -l, %job and children of this run are allowed); the loop stops other processes. Never signal by name or with 0 or -1." \
        "$SHIM_HIT" "$@"
}
