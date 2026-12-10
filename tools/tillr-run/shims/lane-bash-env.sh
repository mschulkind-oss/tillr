#!/usr/bin/env bash
#
# lane-bash-env.sh — the lane shim layer for every non-interactive bash a run spawns.
#
# tillr-run names this file in TILLR_SEAT_BASH_ENV (which tools/tillr-trace/bash-shim.sh
# sources) and, when nothing wraps the adapter in bash-shim.sh, in BASH_ENV. It sits next
# to the read-only config.env the runner wrote and:
#   1. returns at once when this shell already ran it (the PID sentinel), so the two
#      routes in never double-source it;
#   2. re-reads config.env, so the pinned boundary paths cannot be edited from the shell;
#   3. puts $TILLR_SHIM_BIN back on PATH if a startup file dropped it (behind any
#      read-only triage-guard bin directory);
#   4. defines kill(): `kill -l` and %job specs reach the builtin, a pid or process group goes to
#      $TILLR_SHIM_BIN/kill, which signals only what this run started;
#   5. runs the hooks it displaced: TILLR_PREV_SEAT_BASH_ENV (the triage guard's) and
#      TILLR_PREV_BASH_ENV (the caller's BASH_ENV, usually bash-shim.sh), each once.

if [ "${__TILLR_LANE_BASH_ENV_PID:-}" = "$$" ]; then
    return 0 2>/dev/null || exit 0
fi
__TILLR_LANE_BASH_ENV_PID=$$
export __TILLR_LANE_BASH_ENV_PID

__tillr_lane_self=${BASH_SOURCE[0]:-}
__tillr_lane_caller=${BASH_SOURCE[1]:-}
__tillr_lane_dir=
if [ -n "$__tillr_lane_self" ]; then
    __tillr_lane_dir=$(cd "$(dirname "$__tillr_lane_self")" 2>/dev/null && pwd -P)
fi

if [ -n "$__tillr_lane_dir" ] && [ -r "$__tillr_lane_dir/config.env" ]; then
    . "$__tillr_lane_dir/config.env"
elif [ -n "${TILLR_SHIM_CONFIG:-}" ] && [ -r "$TILLR_SHIM_CONFIG" ]; then
    . "$TILLR_SHIM_CONFIG"
fi

if [ -n "${TILLR_SHIM_BIN:-}" ]; then
    __tillr_new_path=
    __tillr_seen_self=0
    __tillr_ifs=$IFS
    IFS=:
    case $- in *f*) __tillr_f=1 ;; *) __tillr_f=0; set -f ;; esac
    for __tillr_d in $PATH; do
        [ -n "$__tillr_d" ] || continue
        case $__tillr_d in
            "$TILLR_SHIM_BIN" | "$TILLR_SHIM_BIN"/)
                if [ "$__tillr_seen_self" = 0 ]; then
                    __tillr_seen_self=1
                    __tillr_new_path=${__tillr_new_path:+$__tillr_new_path:}$__tillr_d
                fi
                continue
                ;;
        esac
        if [ -f "$__tillr_d/../lib/shim-lib.sh" ] && { [ -f "$__tillr_d/../config.env" ] || [ -f "$__tillr_d/../.ready" ]; }; then
            continue
        fi
        __tillr_new_path=${__tillr_new_path:+$__tillr_new_path:}$__tillr_d
    done
    [ "$__tillr_f" = 1 ] || set +f
    IFS=$__tillr_ifs
    if [ "$__tillr_seen_self" = 0 ]; then
        if [ -n "${TILLR_TRIAGE_GUARD_BIN:-}" ] && [ "${__tillr_new_path%%:*}" = "$TILLR_TRIAGE_GUARD_BIN" ]; then
            __tillr_new_path=$TILLR_TRIAGE_GUARD_BIN:$TILLR_SHIM_BIN${__tillr_new_path#"$TILLR_TRIAGE_GUARD_BIN"}
        else
            __tillr_new_path=$TILLR_SHIM_BIN${__tillr_new_path:+:$__tillr_new_path}
        fi
    fi
    PATH=$__tillr_new_path
    export PATH
    unset __tillr_new_path __tillr_seen_self __tillr_ifs __tillr_f __tillr_d
fi

__tillr_lane_prev_seat=${TILLR_PREV_SEAT_BASH_ENV:-}
if [ -n "$__tillr_lane_prev_seat" ] && [ "$__tillr_lane_prev_seat" != "$__tillr_lane_self" ] && [ -r "$__tillr_lane_prev_seat" ]; then
    . "$__tillr_lane_prev_seat"
fi

# The builtin cannot be shadowed from PATH, so a function carries the same rule into `bash -c`.
# -l/-L list signals and %job specs name this shell's own jobs: neither reaches another process.
kill() {
    if [ -z "${TILLR_SHIM_BIN:-}" ] || [ ! -x "$TILLR_SHIM_BIN/kill" ]; then
        builtin kill "$@"
        return
    fi
    local __a __target=0 __job=0 __end=0 __skip=0
    for __a in "$@"; do
        if [ "$__skip" = 1 ]; then
            __skip=0
            continue
        fi
        if [ "$__end" = 0 ]; then
            case $__a in
                -l | -L | -l* | -L* | --list | --table)
                    builtin kill "$@"
                    return
                    ;;
                --) __end=1; continue ;;
                -s | -n | -q) __skip=1; continue ;;
                -[A-Za-z]*) continue ;;
            esac
        fi
        case $__a in
            -[0-9]*) [ "$__end" = 0 ] && [ "$__target" = 0 ] && [ "$__job" = 0 ] && continue ;;
        esac
        case $__a in
            %*) __job=1 ;;
            *) __target=1 ;;
        esac
    done
    if [ "$__job" = 1 ] && [ "$__target" = 0 ]; then
        builtin kill "$@"
        return
    fi
    command "$TILLR_SHIM_BIN/kill" "$@"
}

# Sourced from bash-shim.sh, the tracer is already running: chain to nothing.
__tillr_lane_prev=
case $__tillr_lane_caller in
    */bash-shim.sh) ;;
    *)
        __tillr_lane_prev=${TILLR_PREV_BASH_ENV:-}
        if [ -z "$__tillr_lane_prev" ] && [ -n "${TILLR_TRACE_DIR:-}" ] && [ -n "${TILLR_BASH_SHIM:-}" ]; then
            __tillr_lane_prev=$TILLR_BASH_SHIM
        fi
        if [ "$__tillr_lane_prev" = "$__tillr_lane_self" ] || [ "$__tillr_lane_prev" = "$__tillr_lane_prev_seat" ] ||
            [ ! -r "$__tillr_lane_prev" ]; then
            __tillr_lane_prev=
        fi
        ;;
esac

# Everything but __tillr_lane_prev is cleaned up before the tracer is sourced: bash-shim.sh
# installs its DEBUG trap as its last statement, so any command after it would be recorded
# as work the run did.
unset __tillr_lane_self __tillr_lane_caller __tillr_lane_dir __tillr_lane_prev_seat
if [ -n "$__tillr_lane_prev" ]; then
    . "$__tillr_lane_prev"
fi
